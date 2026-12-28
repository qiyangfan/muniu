// Anthropic Messages 入站 handler：
// POST /v1/messages 边缘翻译为规范 chat 请求后委托既有管道；非流式整体改写为 message
// 对象，流式经 SSE 编码器映射为 message_start/content_block_*/message_delta/message_stop
// 事件序列，此为翻译路径。直通：原始体经 context 传入管道，候选为 anthropic 适配器时
// 出站用客户端原始字节，writer 切直通模式恒等透传，零反向映射，真实 usage 直达。
// 惰性拒绝：翻译失格在别名含直通候选时放行直通，翻译路径实际被需要时升格既有 400。
// 鉴权适配在装配层 server.AdaptAnthropicKey：x-api-key 映射为 Bearer，先于 verifier 生效。
package proxy

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"

	"github.com/solvela/muniu/internal/logging"
	"github.com/solvela/muniu/internal/protocol"
)

// HandlerMessages POST /v1/messages，须挂全链：auth → quota → ratelimit → 本 handler → chat 管道。
func (p *Proxy) HandlerMessages() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxInboundBody))
		if err != nil {
			writeMessagesError(w, http.StatusBadRequest, "invalid_request_error", "请求体过大或不可读")
			return
		}
		res := protocol.TranslateMessagesRequestEx(body)
		if res.Fatal != nil {
			writeMessagesError(w, http.StatusBadRequest, "invalid_request_error", messagesFatalMessage(res.Fatal))
			return
		}
		// 惰性拒绝别名级预判：无直通资格候选的别名即时 400，时序与形态保持一致
		if res.Ineligible != nil && !p.aliasNative(protocol.InboundMessages, res.Model) {
			writeMessagesError(w, http.StatusBadRequest, "invalid_request_error",
				messagesRejectMessage(messagesCode(res.Ineligible)))
			return
		}
		nat := &inboundNative{proto: protocol.InboundMessages, raw: body, model: res.Model, stream: res.Stream}
		if res.Ineligible != nil {
			nat.ineligCode = messagesCode(res.Ineligible)
			nat.ineligMsg = messagesRejectMessage(nat.ineligCode)
		}
		// canonical chat 字节替换入站体，失格请求无 canonical、原始体直通：
		// 治理 Raw 层、缓存指纹、适配器透传等下游与等价 chat 完全同构
		payload := body
		if res.Chat != nil {
			payload = res.Chat.Raw
		}
		r2 := rebuildInboundRequest(r, nat, payload)

		msgID := "msg_" + logging.RequestIDFrom(r.Context())
		if res.Stream {
			sw := &messagesStreamWriter{enc: protocol.NewMessagesStreamEncoder(msgID, res.Model)}
			sw.ResponseWriter = w
			sw.sink = sw // 骨架协议钩子回接自身
			defer sw.finish()
			p.handleChat(sw, r2)
			return
		}
		nw := &messagesNonStreamWriter{
			bufferedNonStreamCore: bufferedNonStreamCore{
				ResponseWriter: w,
				rewriteSuccess: func(body []byte) []byte {
					if rewritten, err := protocol.MessageFromChat(body, msgID, res.Model); err == nil {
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

// messagesFatalMessage 翻译致命错误的对外文案：带码归类者给具体码对应提示，否则给通用格式提示。
func messagesFatalMessage(fatal error) string {
	var ue *protocol.MessagesUnsupportedError
	if errors.As(fatal, &ue) {
		return messagesRejectMessage(ue.Code)
	}
	return "请求不符合 Anthropic Messages 格式"
}

// messagesCode 从失格错误抽取错误码，非本协议错误给空码。
func messagesCode(err error) string {
	var ue *protocol.MessagesUnsupportedError
	if errors.As(err, &ue) {
		return ue.Code
	}
	return ""
}

// aliasNative 别名级直通资格预判，作为惰性拒绝的即时 400 判据。
func (p *Proxy) aliasNative(proto protocol.InboundProtocol, alias string) bool {
	snap := p.topo.Load()
	cands, ok := snap.routes[alias]
	if !ok {
		return false
	}
	return aliasHasNative(snap, proto, cands)
}

func messagesRejectMessage(code string) string {
	switch code {
	case protocol.CodeContentBlockUnsupported:
		return "v1 仅支持 text/tool_use/tool_result 内容块(不支持 image 等多模态输入)"
	default:
		return "请求不符合 Anthropic Messages 格式"
	}
}

// writeMessagesError 写 Anthropic 错误形态，翻译期失败专用。
func writeMessagesError(w http.ResponseWriter, status int, typ, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"type":  "error",
		"error": map[string]any{"type": typ, "message": msg},
	})
}

// ---- 非流式：骨架承载状态位与缓冲；翻译路径 200 成功体改写为 message 对象，
// 错误信封原样透传（bufferErrors=false） ----

type messagesNonStreamWriter struct {
	bufferedNonStreamCore
}

// flush 在委托返回后执行：翻译路径 200 成功体经 rewriteSuccess 钩子改写为 message 对象
// (core 通用 flush 单点)，直通恒等写无缓冲。
func (w *messagesNonStreamWriter) flush() {
	w.writeSuccessTranslated()
}

// ---- 流式：骨架承载直通位、分帧泵与首帧不变式；协议差异经 sink 注入，
// [DONE] 转 message_delta+message_stop，流中错误帧转 error ----

type messagesStreamWriter struct {
	sseStreamCore
	enc *protocol.MessagesStreamEncoder
}

// initEvent created 首帧不变式事件：message_start。
func (w *messagesStreamWriter) initEvent() []byte { return w.enc.Init() }

func (w *messagesStreamWriter) feedEvents(line string) [][]byte { return w.enc.Feed([]byte(line)) }

func (w *messagesStreamWriter) failedEvent(msg string) []byte { return w.enc.Failed(msg) }

func (w *messagesStreamWriter) doneEvents() [][]byte { return w.enc.Complete() }

// interrupted 流已开始未收尾的断流兜底(finish 单模板经 sink 注入):合成协议失败事件。
func (w *messagesStreamWriter) interrupted() []byte { return w.failedEvent(sseAbortMsg) }

// finishClean 无终止标记协议的干净收尾：由 streamFinalizer 在上游 StreamCloseDone 关流时触发，
// 与 [DONE] 同语义，终态两连发后吞掉后续。
func (w *messagesStreamWriter) finishClean() {
	if w.finished {
		return
	}
	w.complete()
}

// rewriteResidual 流未开始时的 tail 残留处理：管道错误信封改写为 Anthropic error JSON，
// 解析失败宁原样透传。状态码已由管道 WriteHeader 写出，不可重复，此处仅改写 body 形态。
// 探测与兜底文案共用 sse 层单源(probeSSEErrorFallback+pipelineFailedMsg)。
func (w *messagesStreamWriter) rewriteResidual() {
	if len(w.tail) == 0 {
		return
	}
	msg, errType, ok := probeSSEErrorFallback(string(bytes.TrimSpace(w.tail)), pipelineFailedMsg)
	if !ok {
		_, _ = w.ResponseWriter.Write(w.tail)
		w.tail = nil
		return
	}
	// 管道错误类型映射为 Anthropic 原生类型，词汇表与翻译期 writeMessagesError 一致；
	// 无对应物的类型维持 api_error 兜底，语义由 HTTP 状态码承载
	typ := messagesPipelineErrorTypeOf(errType)
	// 必须直写底层 ResponseWriter：经 wrapper 会再次进 tail 被丢弃，finish 是最后一步
	w.Header().Set("Content-Type", "application/json")
	b, _ := json.Marshal(map[string]any{
		"type":  "error",
		"error": map[string]any{"type": typ, "message": msg},
	})
	_, _ = w.ResponseWriter.Write(append(b, '\n'))
	w.tail = nil
}

// messagesPipelineErrorTypeOf 管道错误类型映射为 Anthropic 原生错误类型，供流式 finish 改写使用。
// 词汇表与翻译期 writeMessagesError 一致：同一协议路径只有一套错误形态。
// 有官方对应物的五类精确映射；quota_exceeded/timeout/upstream_error/internal 及未知类型
// 维持 api_error 兜底，语义由 HTTP 状态码承载，不发明 Anthropic 不存在的类型。
func messagesPipelineErrorTypeOf(typ string) string {
	switch typ {
	case protocol.TypeBadRequest:
		return "invalid_request_error"
	case protocol.TypeAuthFailed:
		return "authentication_error"
	case protocol.TypeForbidden:
		return "permission_error"
	case protocol.TypeNotFound:
		return "not_found_error"
	case protocol.TypeRateLimited:
		return "rate_limit_error"
	default:
		return "api_error"
	}
}
