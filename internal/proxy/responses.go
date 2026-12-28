// Responses 入站 handler：
// POST /v1/responses 边缘翻译为规范 chat 请求后委托既有管道；非流式响应整体改写为
// Responses 对象，流式经 SSE 编码器映射为最小事件集，此为翻译路径。直通：候选声明
// native_responses 时出站用客户端原始字节，writer 直通模式恒等透传，input_image 等
// 部件原生支持；有状态请求 previous_response_id 走粘性路由，见 affinity.go。
// 翻译失败即危险字段在进入管道前 fail-fast；失格在无直通候选别名上即时 400。
package proxy

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"time"

	"github.com/solvela/muniu/internal/adapter"
	"github.com/solvela/muniu/internal/logging"
	"github.com/solvela/muniu/internal/protocol"
)

// HandlerResponses POST /v1/responses，须挂全链：auth → quota → ratelimit → 本 handler → chat 管道。
func (p *Proxy) HandlerResponses() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxInboundBody))
		if err != nil {
			p.writeError(w, r, protocol.TypeBadRequest, "bad_request", "请求体过大或不可读")
			return
		}
		res := protocol.TranslateResponsesRequestEx(body)
		if res.Fatal != nil {
			p.rejectResponses(w, r, res.Fatal, "input_invalid", "请求不符合 OpenAI Responses 格式")
			return
		}
		// 惰性拒绝别名级预判：无 native_responses 声明候选的别名即时 400
		if res.Ineligible != nil && !p.aliasNative(protocol.InboundResponses, res.Model) {
			p.rejectResponses(w, r, res.Ineligible, "input_invalid", "")
			return
		}
		nat := responsesInboundNative(res, body)
		// canonical chat 字节替换入站体，失格与状态请求无 canonical 或旁路缓存，原始体直通：
		// 治理 Raw 层、缓存指纹、适配器透传等下游与等价 chat 完全同构
		payload := body
		if res.Chat != nil {
			payload = res.Chat.Raw
		}
		r2 := rebuildInboundRequest(r, nat, payload)

		respID := "resp_" + logging.RequestIDFrom(r.Context())
		if res.Stream {
			sw := &responsesStreamWriter{enc: protocol.NewResponsesStreamEncoder(respID, res.Model)}
			sw.ResponseWriter = w
			sw.sink = sw // 骨架协议钩子回接自身
			defer sw.finish()
			p.handleChat(sw, r2)
			return
		}
		nw := &responsesNonStreamWriter{
			bufferedNonStreamCore: bufferedNonStreamCore{
				ResponseWriter: w,
				rewriteSuccess: func(body []byte) []byte {
					if rewritten, err := protocol.ResponsesObjectFromChat(body, respID); err == nil {
						return rewritten
					}
					return body
				},
			},
		}
		defer nw.flush()
		p.handleChat(nw, r2)
	})
}

// rejectResponses 按 ResponsesUnsupportedError 写 400；其他错误用给出的兜底语义。
func (p *Proxy) rejectResponses(w http.ResponseWriter, r *http.Request, err error, fallbackCode, fallbackMsg string) {
	var ue *protocol.ResponsesUnsupportedError
	if errors.As(err, &ue) {
		p.writeError(w, r, protocol.TypeBadRequest, ue.Code, responsesRejectMessage(ue.Code))
		return
	}
	if fallbackMsg == "" {
		fallbackMsg = responsesRejectMessage(fallbackCode)
	}
	p.writeError(w, r, protocol.TypeBadRequest, fallbackCode, fallbackMsg)
}

// responsesInboundNative 组装原生入站描述，并带上别名级不可用原因。
func responsesInboundNative(res *protocol.TranslationResult, body []byte) *inboundNative {
	nat := &inboundNative{proto: protocol.InboundResponses, raw: body,
		model: res.Model, stream: res.Stream, prevID: res.PrevID}
	var ue *protocol.ResponsesUnsupportedError
	if res.Ineligible != nil && errors.As(res.Ineligible, &ue) {
		nat.ineligCode = ue.Code
		nat.ineligMsg = responsesRejectMessage(ue.Code)
	}
	return nat
}

// HandlerResponsesStateless GET /v1/responses/{id}，按亲和分域：
// 亲和已知时代理转发亲和 provider 并原样返回，即对服务端状态的查询；
// 亲和未知恒 404 自解释：代理过不代表之后可查。
func (p *Proxy) HandlerResponsesStateless() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		respID := r.PathValue("id")
		if r.Method != http.MethodGet && r.Method != http.MethodDelete {
			p.writeError(w, r, protocol.TypeBadRequest, "bad_request", "状态 lane 仅支持 GET/DELETE")
			return
		}
		provider, ok := p.affinity.Get(respID, apiKeyIDOf(r))
		if !ok {
			p.writeStatelessNotFound(w, r)
			return
		}
		p.proxyStateless(w, r, respID, provider)
	})
}

func (p *Proxy) writeStatelessNotFound(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(protocol.StatusForType(protocol.TypeNotFound))
	_ = json.NewEncoder(w).Encode(protocol.NewErrorEnvelope(
		protocol.TypeNotFound, "response_not_found", "无状态网关不存储 response", logging.RequestIDFrom(r.Context())))
}

// proxyStateless 代理转发：取 key 确认域内可用性，经 NativeFetch 原样透传状态、头、体。
func (p *Proxy) proxyStateless(w http.ResponseWriter, r *http.Request, respID, provider string) {
	release, ok := p.acquireTenant(r)
	if !ok {
		p.writeError(w, r, protocol.TypeRateLimited, "tenant_inflight_exceeded", "租户在途并发已达上限,请稍后重试")
		return
	}
	defer release()
	snap := p.topo.Load()
	opCtx, cancel := context.WithTimeout(r.Context(), p.timeouts.FirstToken)
	defer cancel()
	upstream, upReq, ok := p.statelessRequest(w, r, opCtx, snap, provider, respID)
	if !ok {
		return
	}
	resp, err := upstream.Do(upReq) //nolint:gosec // 目标为上一步构造的渠道出站请求
	if err != nil {
		p.writeError(w, r, protocol.TypeUpstreamError, "upstream_error", "上游查询失败")
		return
	}
	defer func() { _ = resp.Body.Close() }()
	if ct := resp.Header.Get("Content-Type"); ct != "" {
		w.Header().Set("Content-Type", ct)
	}
	w.WriteHeader(resp.StatusCode)
	_, _ = io.Copy(w, resp.Body)
}

// statelessRequest 解析目标、取 key 并构造出站请求；不可用时已写错误响应。
func (p *Proxy) statelessRequest(w http.ResponseWriter, r *http.Request, ctx context.Context,
	snap *topologySnapshot, provider, respID string) (*http.Client, *http.Request, bool) {
	if p.healthLaneContracted(provider) {
		p.writeError(w, r, protocol.TypeUnavailable, providerCircuitOpenCode,
			"上游渠道处于健康熔断期,状态查询暂不可用")
		return nil, nil, false
	}
	// oauth 收窄防御检查:responses 状态 lane 不可达 oauth 渠道(创建侧已收窄,此处兜底
	// 亲和条目指向已改声明的渠道),上游零调用
	if snap.authModes[provider] == adapter.AuthOAuth {
		p.writeError(w, r, protocol.TypeBadRequest, oauthLaneUnsupportedCode,
			"OAuth 订阅渠道不支持 responses 状态 lane")
		return nil, nil, false
	}
	ad, ok := snap.adapters[provider]
	if !ok {
		p.writeError(w, r, protocol.TypeInternal, "adapter_missing", "内部配置错误: 适配器未注册")
		return nil, nil, false
	}
	fetcher, ok := ad.(adapter.NativeFetcher)
	if !ok {
		p.writeError(w, r, protocol.TypeInternal, "adapter_missing", "内部配置错误: 适配器不支持状态查询")
		return nil, nil, false
	}
	pool := snap.pools[provider]
	key := pool.Pick(time.Now())
	if key == nil {
		p.writeError(w, r, protocol.TypeRateLimited, "all_candidates_failed", "上游供应商暂时不可用(key 池不可用)")
		return nil, nil, false
	}
	out, err := fetcher.PrepareNativeFetch(r.Method, respID, key.Value)
	if err != nil {
		p.writeError(w, r, protocol.TypeInternal, "internal", "出站请求构造失败")
		return nil, nil, false
	}
	upReq, err := http.NewRequestWithContext(ctx, r.Method, out.URL, //nolint:gosec // 渠道 base_url + PathEscape(respID)
		nil)
	if err != nil {
		p.writeError(w, r, protocol.TypeInternal, "internal", "出站请求构造失败")
		return nil, nil, false
	}
	for k, vs := range out.Header {
		for _, v := range vs {
			upReq.Header.Add(k, v)
		}
	}
	return p.clientFor(snap, provider), upReq, true
}

func responsesRejectMessage(code string) string {
	switch code {
	case protocol.CodePreviousResponseIDUnsupported:
		return "无状态网关不支持 previous_response_id(服务端不存储会话),请自行回传完整上下文"
	case protocol.CodeBackgroundUnsupported:
		return "不支持 background 后台模式"
	case protocol.CodeInputItemUnsupported:
		return "v1 仅支持文本与函数调用项(不支持 input_image 等多模态输入)"
	default:
		return "请求不符合 OpenAI Responses 格式"
	}
}

// ---- 非流式：骨架承载状态位与缓冲；翻译路径 flush 把 200 成功体改写为 Responses 对象，
// 错误信封原样透传（bufferErrors=false） ----

type responsesNonStreamWriter struct {
	bufferedNonStreamCore
}

// flush 在委托返回后执行：翻译路径 200 成功体经 rewriteSuccess 钩子改写为 Responses 对象
// (core 通用 flush 单点)，直通恒等写无缓冲。
func (w *responsesNonStreamWriter) flush() {
	w.writeSuccessTranslated()
}

// ---- 流式：骨架承载直通位、分帧泵与首帧不变式；协议差异经 sink 注入，[DONE] 转 completed ----

type responsesStreamWriter struct {
	sseStreamCore
	enc *protocol.ResponsesStreamEncoder
}

// initEvent created 首帧不变式事件：response.created。
func (w *responsesStreamWriter) initEvent() []byte { return w.enc.Init() }

func (w *responsesStreamWriter) feedEvents(line string) [][]byte { return w.enc.Feed([]byte(line)) }

func (w *responsesStreamWriter) failedEvent(msg string) []byte { return w.enc.Failed(msg) }

func (w *responsesStreamWriter) doneEvents() [][]byte { return [][]byte{w.enc.Complete()} }

// interrupted 流已开始未收尾的断流兜底(finish 单模板经 sink 注入):合成协议失败事件。
func (w *responsesStreamWriter) interrupted() []byte { return w.failedEvent(sseAbortMsg) }

// rewriteResidual 流未开始时的 tail 残留处理：管道错误信封原样透传，状态码已由
// 管道 WriteHeader 写出，不可重复，此处仅透传 body。
func (w *responsesStreamWriter) rewriteResidual() {
	if len(w.tail) > 0 {
		_, _ = w.ResponseWriter.Write(w.tail)
		w.tail = nil
	}
}

// appendSSE 事件对象转 SSE 帧，加 data: 前缀与空行。
func appendSSE(event []byte) []byte {
	out := make([]byte, 0, len(event)+8)
	out = append(out, sseDataPrefix...)
	out = append(out, event...)
	out = append(out, '\n', '\n')
	return out
}
