package proxy

import (
	"io"
	"net/http"
	"sync/atomic"
	"time"

	"github.com/solvela/muniu/internal/adapter"
	"github.com/solvela/muniu/internal/auth"
	"github.com/solvela/muniu/internal/config"
	"github.com/solvela/muniu/internal/failover"
	"github.com/solvela/muniu/internal/keypool"
	"github.com/solvela/muniu/internal/metering"
	"github.com/solvela/muniu/internal/protocol"
)

// maxImageRequestBody images 请求体上限 4MiB,同步生成的 prompt 载荷远小于 chat。
const maxImageRequestBody = 4 << 20

// maxImageResponse images 响应体上限 64MiB,超限或中断不交付半包(ADR-0016)。
const maxImageResponse = 64 << 20

// HandlerImages 同步生成不进入 chat 翻译或语义缓存。
func (p *Proxy) HandlerImages() http.Handler { return http.HandlerFunc(p.handleImages) }

func (p *Proxy) handleImages(w http.ResponseWriter, r *http.Request) {
	tw := &trackWriter{ResponseWriter: w}
	release, ok := p.acquireTenant(r)
	if !ok {
		p.writeError(tw, r, protocol.TypeRateLimited, "tenant_inflight_exceeded", "租户在途并发已达上限,请稍后重试")
		return
	}
	defer release()
	body, err := io.ReadAll(http.MaxBytesReader(tw, r.Body, maxImageRequestBody))
	if err != nil {
		p.writeError(tw, r, protocol.TypeBadRequest, "bad_request", "请求体过大或不可读")
		return
	}
	req, err := protocol.ParseImageRequest(body)
	if err != nil {
		p.writeError(tw, r, protocol.TypeBadRequest, "bad_request", "请求不符合 images 格式")
		return
	}
	topo := p.topo.Load() // 请求入口加载一次，全程同一快照
	cands, ok := topo.routes[req.Model]
	if !ok || len(cands) == 0 {
		p.writeError(tw, r, protocol.TypeBadRequest, "model_not_found", "模型别名不存在: "+req.Model)
		return
	}
	// key 级模型白名单闸之一：先于插件钩子，被拒请求不产生插件副作用（与 embeddings/multimodal 同链序）
	if !p.enforceModelAllowlist(tw, r, req.Model) {
		return
	}
	req, cands, done := p.imagePluginHook(tw, r, topo, body, req, cands)
	if done {
		return
	}
	cost, currency, over := p.imagePreflight(tw, r, req)
	if over {
		return
	}
	p.runImageCandidates(tw, r, topo, req, cands, cost, currency)
}

// imagePluginHook 插件改写钩子：与 chat/embeddings 同走 parsedModelHook 公共链——
// 改写产物重解析、按最终别名重路由并复核白名单后留痕，回写请求与候选。
func (p *Proxy) imagePluginHook(tw *trackWriter, r *http.Request, topo *topologySnapshot, body []byte,
	req *protocol.ImageRequest, cands []config.Candidate) (*protocol.ImageRequest, []config.Candidate, bool) {
	failed := parsedModelHook(p, tw, r, topo, body, "插件改写后请求非法",
		func(b []byte) (*protocol.ImageRequest, string, error) {
			parsed, err := protocol.ParseImageRequest(b)
			if err != nil {
				return nil, "", err
			}
			return parsed, parsed.Model, nil
		},
		func(nreq *protocol.ImageRequest, model string) {
			req, cands = nreq, topo.routes[model]
		})
	return req, cands, failed
}

// imagePreflight 生成成本预检：价目缺失按 0 成本，超 key 单请求预算即 402。
func (p *Proxy) imagePreflight(tw *trackWriter, r *http.Request, req *protocol.ImageRequest) (int64, string, bool) {
	price := p.imagePricing.Get(req.Model)
	if price == nil {
		return 0, p.settlement, false
	}
	cost, err := price.Cost(req.TierKey(), req.N)
	if err != nil {
		p.writeError(tw, r, protocol.TypeBadRequest, "bad_request", "生成成本超出整数范围")
		return 0, price.Currency, true
	}
	info := auth.KeyFrom(r.Context())
	if info != nil && info.MaxRequestCostCredits > 0 && cost > info.MaxRequestCostCredits {
		p.writeError(tw, r, protocol.TypeQuotaExceeded, costBudgetExceededCode, "单请求成本预算已超限")
		return cost, price.Currency, true
	}
	return cost, price.Currency, false
}

// runImageCandidates 候选循环入口:差异面收进 laneSpec,骨架见 runLaneCandidates。
func (p *Proxy) runImageCandidates(tw *trackWriter, r *http.Request, topo *topologySnapshot,
	req *protocol.ImageRequest, cands []config.Candidate, cost int64, currency string) {
	p.runLaneCandidates(tw, r, topo, toFailoverCandidates(cands), &laneSpec{
		label:        "images lane",
		allFailedMsg: "上游供应商暂时不可用,已尝试全部候选",
		attempt: func(cand failover.Candidate, key *keypool.Key, m *meterState) (bool, failover.ErrorClass) {
			return p.attemptImages(tw, r, topo, topo.adapters[cand.Provider], cand, key, req, m)
		},
		afterAttempt: func(cand failover.Candidate, m *meterState) *meterState {
			p.recordImages(r, req.Model, cand, m, cost, currency)
			return nil
		},
		onReturn: p.returnClassEnvelope,
	})
}

// imageFail 统一失败出口：落分类并终结请求。
func imageFail(m *meterState, c failover.ErrorClass) (bool, failover.ErrorClass) {
	m.status, m.class = statusError, c
	return true, c
}

func (p *Proxy) attemptImages(w http.ResponseWriter, r *http.Request, topo *topologySnapshot, ad adapter.Adapter,
	cand failover.Candidate, key *keypool.Key, req *protocol.ImageRequest,
	m *meterState) (bool, failover.ErrorClass) {
	upstream := p.clientFor(topo, cand.Provider)
	prep, ok := ad.(adapter.ImagePreparer)
	if !ok {
		p.writeError(w, r, protocol.TypeBadRequest, "images_not_supported", "该供应商适配器不支持 images")
		return imageFail(m, failover.ClassBadRequest)
	}
	out, err := prep.PrepareImages(req, cand.Model, key.Value)
	if err != nil {
		p.writeError(w, r, protocol.TypeBadRequest, "bad_request", "出站请求构造失败")
		return imageFail(m, failover.ClassBadRequest)
	}
	// images 出站构造失败不写信封直接归类,与翻译路径的信封语义差异经 startFailure 注入。
	iss := p.issueUpstream(w, r, upstream, out, m, nil,
		func() (bool, failover.ErrorClass) { return imageFail(m, failover.ClassUnknown) })
	// resp 为 nil 即出站阶段已终结:handled=true(已写信封/断连静默)或 false(dial 失败/首 token
	// 超时,候选循环换道),原样上抛,与旧内联早退逐点一致。
	if iss.resp == nil {
		return iss.handled, iss.class
	}
	defer iss.cancel()
	defer func() { _ = iss.resp.Body.Close() }()
	if iss.resp.StatusCode < 200 || iss.resp.StatusCode >= 300 {
		return p.imageNon2xx(r, ad, m, iss.resp)
	}
	return p.imageResponse(w, r, iss.resp, iss.fired, m)
}

// imageResponse 读取、限长并回写图像响应；读失败区分客户端取消与截断。
func (p *Proxy) imageResponse(w http.ResponseWriter, r *http.Request, resp *http.Response,
	fired *atomic.Bool, m *meterState) (bool, failover.ErrorClass) {
	// 完整读取前不提交任何客户端字节;恰达上限与截断的判别在 readBodyCapped 单点。
	b, rerr, truncated := readBodyCapped(resp.Body, maxImageResponse)
	if rerr != nil && (r.Context().Err() != nil || fired.Load()) {
		return p.classifyTransportErr(w, r, rerr, fired, m)
	}
	if rerr != nil || truncated {
		return imageFail(m, failover.ClassMidStreamFail)
	}
	if ct := resp.Header.Get("Content-Type"); ct != "" {
		w.Header().Set("Content-Type", ct)
	}
	w.WriteHeader(resp.StatusCode)
	n, err := w.Write(b)
	if err != nil || n != len(b) {
		m.status = statusClientCancel
		m.class = failover.ClassContextCanceled
		return true, m.class
	}
	return true, ""
}

// imageNon2xx 图像上游非 2xx：归类并记录可读 message，信封由候选循环统一输出。
func (p *Proxy) imageNon2xx(r *http.Request, ad adapter.Adapter, m *meterState,
	resp *http.Response) (bool, failover.ErrorClass) {
	return true, p.absorbNon2xx(r, ad, m, resp, readNon2xxBody(resp), stashNone)
}

func (p *Proxy) recordImages(r *http.Request, alias string, cand failover.Candidate,
	m *meterState, cost int64, currency string) {
	if p.pipeline == nil {
		return
	}
	tenant, key := meterIdentity(r)
	total := time.Since(m.start).Milliseconds()
	row := metering.NewRow(metering.RowParams{
		RequestID: loggingRequestID(r.Context()), TenantID: tenant, APIKeyID: key,
		ModelAlias: alias, UpstreamModel: cand.Model, Provider: cand.Provider,
		Status: m.status.String(), ErrorClass: errorClassOf(m), TotalMs: total, Currency: currency,
	})
	if m.status == statusOK {
		row.CostCredits = cost
	}
	p.submitMeterRow(cand, alias, m, total, row)
}
