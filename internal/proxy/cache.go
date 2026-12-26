// 语义缓存命中时回放结果；未命中时正常出站，并在成功后尝试写入缓存。
package proxy

import (
	"context"
	"encoding/json"
	"net/http"
	"time"
	"unicode/utf8"

	"github.com/solvela/muniu/internal/auth"
	"github.com/solvela/muniu/internal/failover"
	"github.com/solvela/muniu/internal/metering"
	"github.com/solvela/muniu/internal/protocol"
	"github.com/solvela/muniu/internal/semantic"
)

// cachePhase 保存当前请求的检索结果，供回放或后续写入使用。
type cachePhase struct {
	enabled bool
	fp      string
	vec     []float32
	inputTk int64
}

// lookupCache 执行准入检查、嵌入和两级检索；失败时按未命中处理，不影响请求。
// hit/miss 表示实际检索结果；skip 表示当前请求未参与检索。
func (p *Proxy) lookupCache(r *http.Request, req *protocol.ChatRequest) (*semantic.LookupResult, *cachePhase) {
	if p.cache == nil {
		return nil, nil
	}
	tenantID := ""
	if info := auth.KeyFrom(r.Context()); info != nil {
		tenantID = info.TenantID
	}
	return p.lookupCacheFor(tenantID, r, req)
}

// lookupCacheFor 检索实现，租户显式传参，测试可直达 skip/hit/miss 分支。
func (p *Proxy) lookupCacheFor(tenantID string, r *http.Request,
	req *protocol.ChatRequest) (*semantic.LookupResult, *cachePhase) {
	defer func() { _ = recover() }() // 缓存路径任何 panic 一律吞掉降级，宁缺勿错
	skip := func() (*semantic.LookupResult, *cachePhase) {
		SemanticCacheQueries.Inc(req.Model, "skip")
		return nil, nil
	}
	if tenantID == "" || !p.cacheTenantEnabled(r.Context(), tenantID) {
		return skip()
	}
	// 带工具的请求不参与缓存：二级语义检索按 messages 向量全局 TopK，无法感知 tools 差异，
	// 不同工具定义的同义请求会错拿彼此答案。宁缺勿错，键级 tools 指纹拦不住向量检索。
	if len(req.Tools) > 0 && string(req.Tools) != "null" {
		return skip()
	}
	if !semantic.TemperatureAdmissible(req.Temperature) {
		return skip()
	}
	inputText, err := json.Marshal(req.Messages)
	if err != nil {
		return skip()
	}
	inputTokens, _ := metering.CountTokens(string(inputText), req.Model)
	if inputTokens > semantic.MaxCacheableInputTokens {
		return skip()
	}
	// tools 指纹恒空串：请求级 tools 已整体排除出缓存，Fingerprint 形参保留给未来细粒度准入。
	vec, err := p.cache.EmbedInput(r.Context(), string(inputText))
	if err != nil {
		p.logger.Warn("语义缓存嵌入失败,跳过检索", "request_id", loggingRequestID(r.Context()), "error_detail", err.Error())
		return skip()
	}
	fp := semantic.Fingerprint(req.Model, string(inputText), "")
	res, hit := p.cache.Lookup(r.Context(), tenantID, fp, vec)
	if hit {
		SemanticCacheQueries.Inc(req.Model, "hit")
		return res, &cachePhase{enabled: true, fp: fp, vec: vec, inputTk: inputTokens}
	}
	SemanticCacheQueries.Inc(req.Model, "miss")
	return nil, &cachePhase{enabled: true, fp: fp, vec: vec, inputTk: inputTokens}
}

// storePhase 在成功响应满足准入条件时写入缓存。
// 原生响应另存原始体；canonical 转换失败时仍可原生回放。
func (p *Proxy) storePhase(r *http.Request, ph *cachePhase, req *protocol.ChatRequest,
	cand failover.Candidate, m *meterState, nat *inboundNative) {
	if p.cache == nil || ph == nil || !ph.enabled {
		return
	}
	defer func() { _ = recover() }()
	canonical, ok := cacheCanonical(m)
	if !ok {
		return
	}
	if !cacheAdmissible(canonical, ph.inputTk) {
		return
	}
	if m.nativePath && nat != nil && len(m.outBody) > 0 {
		p.storeNativePhase(r, ph, req, m, nat, canonical)
		return
	}
	if len(canonical) == 0 {
		return
	}
	_ = p.cache.Store(r.Context(), authTenant(r.Context()), ph.fp, req.Model, ph.vec, canonical)
}

// cacheCanonical 取可用于缓存的 canonical 体；原生路径下两侧皆空视为无可存内容。
func cacheCanonical(m *meterState) ([]byte, bool) {
	if !m.nativePath {
		return m.outBody, true
	}
	canonical := m.canonicalBody
	if len(canonical) == 0 && len(m.outBody) == 0 {
		return nil, false
	}
	return canonical, true
}

// cacheAdmissible 无 canonical 体时不写入；有则按响应可缓存性判定。
func cacheAdmissible(canonical []byte, inputTk int64) bool {
	return len(canonical) == 0 || semantic.ResponseAdmissible(canonical, int(inputTk))
}

// storeNativePhase 直通响应双存：原生侧原样体与 canonical 侧并列入库，canonical 缺失占位。
func (p *Proxy) storeNativePhase(r *http.Request, ph *cachePhase, req *protocol.ChatRequest,
	m *meterState, nat *inboundNative, canonical []byte) {
	form := cacheFormNonStream
	if m.stream {
		form = cacheFormStream
	}
	if len(canonical) == 0 {
		canonical = []byte("null") // canonical 缺失占位，response 列 NOT NULL，回放侧按不可回放跳过
	}
	_ = p.cache.StoreNative(r.Context(), authTenant(r.Context()), ph.fp, req.Model, ph.vec,
		canonical, m.outBody, string(nat.proto), form)
}

// cacheReplayable 判断命中条目是否可回放：原生侧同协议同表单，或 canonical 侧非占位存在。
// canonical 缺失且协议或表单不符等情形按未命中继续：命中是优化，不得阻断请求。
func cacheReplayable(res *semantic.LookupResult, nat *inboundNative, stream bool) bool {
	if nat != nil && len(res.NativeResponse) > 0 &&
		res.NativeProto == string(nat.proto) && nativeFormCompatible(res.NativeForm, stream) {
		return true
	}
	return len(res.Response) > 0 && string(res.Response) != "null"
}

// 缓存表单标记，用于原生体回放的表单兼容判定。
const (
	cacheFormStream    = "stream"
	cacheFormNonStream = "nonstream"
)

// replayHit 命中回放：同协议命中且表单兼容时原生体恒等回放，零翻译，writer 直通模式恒等写；
// 跨协议或表单不兼容时走既有 canonical 路径反向映射。
func (p *Proxy) replayHit(w http.ResponseWriter, r *http.Request, res *semantic.LookupResult,
	nat *inboundNative, stream bool) {
	if nat != nil && len(res.NativeResponse) > 0 &&
		res.NativeProto == string(nat.proto) && nativeFormCompatible(res.NativeForm, stream) {
		setWriterNativeMode(w, true)
		h := w.Header()
		if stream {
			h.Set("Content-Type", "text/event-stream")
			h.Set("Cache-Control", "no-cache")
			h.Set("X-Accel-Buffering", "no")
		} else {
			h.Set("Content-Type", "application/json")
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(res.NativeResponse) //nolint:gosec // 条目内容来自本网关上写入的缓存行
		flush(w)
		return
	}
	if stream {
		p.replayStream(w, r, res)
	} else {
		p.replayNonStream(w, r, res)
	}
}

// nativeFormCompatible 判断原生体表单兼容：条目表单与当前请求流式形态一致，流式对流式。
// 未设置表单的条目不可用于原生回放。
func nativeFormCompatible(form string, stream bool) bool {
	if stream {
		return form == cacheFormStream
	}
	return form == cacheFormNonStream
}

// replayNonStream 非流式命中回放：存储的 OpenAI 响应直接写出。
func (p *Proxy) replayNonStream(w http.ResponseWriter, r *http.Request, res *semantic.LookupResult) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(res.Response) //nolint:gosec // 条目内容来自本网关上写入的缓存行
}

// replayStream 流式命中回放：按 chunk 拼包回放，finish_reason=stop，补 [DONE] 干净收尾。
func (p *Proxy) replayStream(w http.ResponseWriter, r *http.Request, res *semantic.LookupResult) {
	var parsed struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
		Usage json.RawMessage `json:"usage"`
	}
	_ = json.Unmarshal(res.Response, &parsed)
	content := ""
	var usage protocol.Usage
	if len(parsed.Choices) > 0 {
		content = parsed.Choices[0].Message.Content
	}
	if len(parsed.Usage) > 0 {
		_ = json.Unmarshal(parsed.Usage, &usage)
	}

	h := w.Header()
	h.Set("Content-Type", "text/event-stream")
	h.Set("Cache-Control", "no-cache")
	h.Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	flush(w)

	frame := func(delta string) {
		_, _ = w.Write([]byte(`data: {"choices":[{"index":0,"delta":{"content":` + mustJSONStr(delta) + `}}]}` + "\n\n"))
		flush(w)
	}
	// 拼包回放：按 64 字节切段模拟流式节奏，纯回放不再请求上游。
	for _, seg := range splitForReplay(content, 64) {
		frame(seg)
	}
	_, _ = w.Write([]byte(`data: {"choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}` + "\n\n"))
	flush(w)
	_, _ = w.Write([]byte("data: [DONE]\n\n"))
	flush(w)
}

// splitForReplay 回放切段：按 size 字节目标切分，但切点必须落在 rune 边界。
// 按字节硬切会把多字节字符劈成非法 UTF-8，经 json.Marshal 被替换为 U+FFFD，
// 命中回放的中文正文永久乱码。
func splitForReplay(content string, size int) []string {
	if size <= 0 || len(content) <= size {
		if content == "" {
			return nil
		}
		return []string{content}
	}
	var out []string
	for i := 0; i < len(content); {
		end := i + size
		if end >= len(content) {
			end = len(content)
		} else {
			for end > i && !utf8.RuneStart(content[end]) {
				end--
			}
		}
		out = append(out, content[i:end])
		i = end
	}
	return out
}

// recordCacheHit 命中行计量：provider=semantic-cache，cost 0。
// TotalMs 记请求入口到命中判定的真实耗时，含嵌入自调用，这是命中路径的主要延迟。
func (p *Proxy) recordCacheHit(r *http.Request, req *protocol.ChatRequest,
	res *semantic.LookupResult, hitStart time.Time) {
	if p.pipeline == nil {
		return
	}
	info := auth.KeyFrom(r.Context())
	tenantID, apiKeyID := "", ""
	if info != nil {
		tenantID, apiKeyID = info.TenantID, info.ID
	}
	p.pipeline.Submit(metering.NewRow(metering.RowParams{
		RequestID: loggingRequestID(r.Context()), TenantID: tenantID, APIKeyID: apiKeyID,
		Provider: "semantic-cache", ModelAlias: req.Model, UpstreamModel: "semantic-cache",
		Stream: req.Stream, Status: "ok",
		Usage: usageOf(res), Currency: metering.DefaultSettlement, TotalMs: time.Since(hitStart).Milliseconds(),
	}))
	// 命中行同入 token 流向序列，口径同落账行：cached 恒 0，provider=semantic-cache
	observeTokens("semantic-cache", req.Model, usageOf(res))
}

// usageOf 从回放体解析 usage，缺失按 0。cached_tokens 恒置 0：命中行未发生上游缓存读，
// 口径固定为 0，不沿用存量的上游命中数。
func usageOf(res *semantic.LookupResult) (u protocol.Usage) {
	if res == nil {
		return
	}
	var parsed struct {
		Usage *protocol.Usage `json:"usage"`
	}
	if err := json.Unmarshal(res.Response, &parsed); err == nil && parsed.Usage != nil {
		u = *parsed.Usage
		u.CachedTokens = 0
	}
	return
}

// authTenant 从 ctx 取租户 id，用于命中行归属。
func authTenant(ctx context.Context) string {
	if info := auth.KeyFrom(ctx); info != nil {
		return info.TenantID
	}
	return ""
}

// mustJSONStr 字符串转 JSON 字符串字面量，含转义。
func mustJSONStr(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}
