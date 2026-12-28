// 百炼原生多模态向量通道保留请求/响应 wire，只在出站前替换路由模型名。
package proxy

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/solvela/muniu/internal/adapter"
	"github.com/solvela/muniu/internal/config"
	"github.com/solvela/muniu/internal/failover"
	"github.com/solvela/muniu/internal/keypool"
	"github.com/solvela/muniu/internal/protocol"
)

// maxMultimodalEmbeddingBody 沿用 embeddings 请求体 16 MiB 上限。
const maxMultimodalEmbeddingBody = 16 << 20

// HandlerMultimodalEmbeddings 挂载百炼原生多模态向量入口。
func (p *Proxy) HandlerMultimodalEmbeddings() http.Handler {
	return http.HandlerFunc(p.handleMultimodalEmbeddings)
}

func (p *Proxy) handleMultimodalEmbeddings(w http.ResponseWriter, r *http.Request) {
	tw := &trackWriter{ResponseWriter: w}
	release, ok := p.acquireTenant(r)
	if !ok {
		p.writeError(tw, r, protocol.TypeRateLimited, "tenant_inflight_exceeded", "租户在途并发已达上限,请稍后重试")
		return
	}
	defer release()
	body, err := io.ReadAll(http.MaxBytesReader(tw, r.Body, maxMultimodalEmbeddingBody))
	if err != nil {
		p.writeError(tw, r, protocol.TypeBadRequest, "bad_request", "请求体过大或不可读")
		return
	}
	req, err := protocol.ParseMultimodalEmbeddingRequest(body)
	if err != nil {
		p.writeError(tw, r, protocol.TypeBadRequest, "bad_request", "请求不符合百炼原生多模态向量格式")
		return
	}
	topo := p.topo.Load()
	cands, ok := topo.routes[req.Model]
	if !ok || len(cands) == 0 {
		p.writeError(tw, r, protocol.TypeBadRequest, "model_not_found", "模型别名不存在: "+req.Model)
		return
	}
	if !p.enforceModelAllowlist(tw, r, req.Model) {
		return
	}
	req, cands, done := p.multimodalPluginHook(tw, r, topo, body, req, cands)
	if done {
		return
	}
	fcs := multimodalCandidates(topo, cands)
	if len(fcs) == 0 {
		p.writeError(tw, r, protocol.TypeBadRequest, "multimodal_embeddings_not_supported",
			"该模型别名没有声明原生多模态向量能力的供应商候选")
		return
	}
	p.runMultimodalCandidates(tw, r, topo, req, fcs)
}

// multimodalPluginHook 插件改写钩子：重解析、重路由与最终别名白名单复核,与 chat 同走公共链。
func (p *Proxy) multimodalPluginHook(tw *trackWriter, r *http.Request, topo *topologySnapshot, body []byte,
	req *protocol.MultimodalEmbeddingRequest,
	cands []config.Candidate) (*protocol.MultimodalEmbeddingRequest, []config.Candidate, bool) {
	failed := parsedModelHook(p, tw, r, topo, body, "插件改写后的请求体不是合法原生请求",
		func(b []byte) (*protocol.MultimodalEmbeddingRequest, string, error) {
			parsed, err := protocol.ParseMultimodalEmbeddingRequest(b)
			if err != nil {
				return nil, "", err
			}
			return parsed, parsed.Model, nil
		},
		func(nreq *protocol.MultimodalEmbeddingRequest, model string) {
			req, cands = nreq, topo.routes[model]
		})
	return req, cands, failed
}

// multimodalCandidates 仅保留声明原生多模态向量能力的候选，其余整路剔除。
func multimodalCandidates(topo *topologySnapshot, cands []config.Candidate) []failover.Candidate {
	fcs := make([]failover.Candidate, 0, len(cands))
	for _, c := range cands {
		prep, ok := topo.adapters[c.Provider].(adapter.MultimodalEmbeddingPreparer)
		if !ok || !prep.SupportsMultimodalEmbeddings(c.Model) {
			continue
		}
		fcs = append(fcs, failover.Candidate{Provider: c.Provider, Model: c.Model, Priority: c.Priority, Weight: c.Weight})
	}
	return fcs
}

func multimodalPreparer(
	topo *topologySnapshot,
	provider string,
) (adapter.Adapter, adapter.MultimodalEmbeddingPreparer) {
	ad := topo.adapters[provider]
	return ad, ad.(adapter.MultimodalEmbeddingPreparer)
}

// runMultimodalCandidates 候选循环入口:差异面收进 laneSpec,骨架见 runLaneCandidates。
// 多模态特有:preparer 按候选各自解析;最后上游响应记入 lastUpstream,候选耗尽时原样透传。
func (p *Proxy) runMultimodalCandidates(tw *trackWriter, r *http.Request, topo *topologySnapshot,
	req *protocol.MultimodalEmbeddingRequest, fcs []failover.Candidate) {
	p.runLaneCandidates(tw, r, topo, fcs, &laneSpec{
		label:        "多模态 embeddings lane",
		allFailedMsg: "上游供应商暂时不可用,已尝试全部支持的候选",
		attempt: func(cand failover.Candidate, key *keypool.Key, m *meterState) (bool, failover.ErrorClass) {
			ad, prep := multimodalPreparer(topo, cand.Provider)
			return p.attemptMultimodalEmbeddings(tw, r, topo, ad, prep, cand, key, req, m)
		},
		afterAttempt: func(cand failover.Candidate, m *meterState) *meterState {
			if m.upstreamStatus != 0 {
				return m
			}
			return nil
		},
		onReturn: p.returnMultimodalEnvelope,
	})
}

// returnMultimodalEnvelope multimodal 的 ActionReturn 信封:有真实上游响应时原样透传,
// 否则按错误分级回写。
func (p *Proxy) returnMultimodalEnvelope(tw *trackWriter, r *http.Request, class failover.ErrorClass, m *meterState) {
	if m.upstreamStatus != 0 {
		writeUpstreamResponse(tw, m.upstreamStatus, m.upstreamHeaders, "", m.upstreamBody)
		return
	}
	p.writeError(tw, r, classToType(class), string(class), m.upstreamMsg)
}

func (p *Proxy) attemptMultimodalEmbeddings(
	w http.ResponseWriter,
	r *http.Request,
	topo *topologySnapshot,
	ad adapter.Adapter,
	prep adapter.MultimodalEmbeddingPreparer, cand failover.Candidate, key *keypool.Key,
	req *protocol.MultimodalEmbeddingRequest, m *meterState) (bool, failover.ErrorClass) {
	m.stream = false
	upstream := p.clientFor(topo, cand.Provider)
	m.normalize = func(raw json.RawMessage) (protocol.Usage, error) {
		return prep.NormalizeMultimodalEmbeddingUsage(raw, cand.Model)
	}
	defer func() { p.record(r, req.Model, cand.Model, cand, string(req.Raw), m) }()
	out, err := prep.PrepareMultimodalEmbeddings(req, cand.Model, key.Value)
	if err != nil {
		p.writeError(w, r, protocol.TypeBadRequest, "bad_request", "出站请求构造失败")
		return true, failover.ClassBadRequest
	}
	// 原生响应必须保留上游重定向；共享 HTTP client 默认会把 301/302 等改为后续响应。
	client := *upstream
	client.CheckRedirect = func(_ *http.Request, _ []*http.Request) error { return http.ErrUseLastResponse }
	// Accept-Encoding 保留客户端协商结果,经 decorate 钩子在出站前注入。
	iss := p.issueUpstream(w, r, &client, out, m, func(upReq *http.Request) {
		upReq.Header.Set("Accept-Encoding", nativeAcceptEncoding(r))
	}, func() (bool, failover.ErrorClass) {
		p.writeError(w, r, protocol.TypeInternal, "internal", "出站请求构造失败")
		return true, failover.ClassUnknown
	})
	// resp 为 nil 即出站阶段已终结:handled=true(已写信封/断连静默)或 false(dial 失败/首 token
	// 超时,候选循环换道),原样上抛,与旧内联早退逐点一致。
	if iss.resp == nil {
		return iss.handled, iss.class
	}
	defer iss.cancel()
	defer func() { _ = iss.resp.Body.Close() }()
	resp := iss.resp
	respBody, rerr, truncated := readBodyCapped(resp.Body, maxNonStreamBody)
	if rerr != nil || truncated {
		return p.multimodalReadErr(r, m, rerr)
	}
	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		return p.multimodalNon2xx(r, ad, m, resp, respBody)
	}
	usage, _ := multimodalUsage(respBody)
	m.absorbUsage(usage) // 无效/缺失帧置估算位
	m.outBody = respBody
	writeUpstreamResponse(w, resp.StatusCode, resp.Header, "", respBody)
	return true, ""
}

// multimodalUsage 提取原生响应 usage；缺失或为 null 时返回 nil,由 absorbUsage 置估算位。
func multimodalUsage(body []byte) (json.RawMessage, bool) {
	var response struct {
		Usage json.RawMessage `json:"usage"`
	}
	if err := json.Unmarshal(body, &response); err != nil || !validUsageRaw(response.Usage) {
		return nil, false
	}
	return response.Usage, true
}

// nativeAcceptEncoding 保留客户端协商结果；缺省 identity：net/http 默认请求 gzip 并透明解压，
// 明确 identity 才能保留原生响应头与 body。
func nativeAcceptEncoding(r *http.Request) string {
	if v := strings.Join(r.Header.Values("Accept-Encoding"), ", "); v != "" {
		return v
	}
	return "identity"
}

// multimodalReadErr 原生多模态向量响应读取失败：断连静默退出，超限或读错归中途断流。
func (p *Proxy) multimodalReadErr(r *http.Request, m *meterState, err error) (bool, failover.ErrorClass) {
	if err == nil {
		err = fmt.Errorf("响应体超过 %d 字节上限", maxNonStreamBody)
	}
	if r.Context().Err() != nil {
		m.status = statusClientCancel
		return true, failover.ClassContextCanceled
	}
	m.status, m.class = statusError, failover.ClassMidStreamFail
	p.logger.Warn("原生多模态向量响应读取失败", "request_id", loggingRequestID(r.Context()), "error_detail", err.Error())
	return false, failover.ClassMidStreamFail
}

// multimodalNon2xx 原生多模态向量非 2xx：暂存原样信封(全头档),交候选循环透传或归类。
func (p *Proxy) multimodalNon2xx(r *http.Request, ad adapter.Adapter,
	m *meterState, resp *http.Response, respBody []byte) (bool, failover.ErrorClass) {
	return true, p.absorbNon2xx(r, ad, m, resp, respBody, stashFullHeaders)
}
