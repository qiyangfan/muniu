// OpenAI 兼容基座供兼容 OpenAI API 的供应商复用；各家差异由 quirk 补丁处理。
package adapter

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"github.com/solvela/muniu/internal/failover"
	"github.com/solvela/muniu/internal/protocol"
)

// OpenAI 是 OpenAI 兼容适配器，保存 provider 的 API 基址。
type OpenAI struct {
	baseURL                      string
	nativeMultimodalEmbeddingURL string
}

// NewOpenAI 创建 OpenAI 兼容适配器。
func NewOpenAI(baseURL, apiKey string) *OpenAI {
	return &OpenAI{baseURL: baseURL}
}

// Prepare 构造 /chat/completions 请求，并改写 model 字段。
func (o *OpenAI) Prepare(in *protocol.ChatRequest, upstreamModel, apiKey string) (*Outbound, error) {
	body, err := protocol.RewriteModel(in.Raw, upstreamModel)
	if err != nil {
		return nil, fmt.Errorf("adapter: 改写出站 body: %w", err)
	}
	h := http.Header{}
	h.Set("Content-Type", "application/json")
	h.Set("Authorization", "Bearer "+apiKey)
	return &Outbound{
		URL:    strings.TrimRight(o.baseURL, "/") + "/chat/completions",
		Header: h,
		Body:   body,
	}, nil
}

// Classify 按 HTTP 状态码归类上游错误。
func (o *OpenAI) Classify(status int, _ []byte) failover.ErrorClass {
	switch {
	case status == http.StatusBadRequest:
		return failover.ClassBadRequest
	case status == http.StatusUnauthorized, status == http.StatusForbidden:
		return failover.ClassAuthFailed
	case status == http.StatusTooManyRequests:
		return failover.ClassRateLimited
	case status >= 500:
		return failover.ClassUpstream5xx
	default:
		return failover.ClassUnknown
	}
}

// openAIUsage 是 OpenAI 响应中的 usage 形态。
type openAIUsage struct {
	PromptTokens     int64 `json:"prompt_tokens"`
	CompletionTokens int64 `json:"completion_tokens"`
	// 平铺方言键：部分上游(Qwen)与 muniu 统一流帧把 cached/reasoning 放在 usage 顶层；
	// 嵌套 details 缺省时回落这两个键，否则流式计量丢 reasoning/cached。
	CachedTokens    int64 `json:"cached_tokens"`
	ReasoningTokens int64 `json:"reasoning_tokens"`
	PromptDetails   struct {
		CachedTokens int64 `json:"cached_tokens"`
	} `json:"prompt_tokens_details"`
	CompletionDetails struct {
		ReasoningTokens int64 `json:"reasoning_tokens"`
	} `json:"completion_tokens_details"`
}

// NormalizeUsage 将 OpenAI usage 转为统一形态；缺失字段按 0 处理。
// cached/reasoning 嵌套 details 优先，缺省回落平铺方言键(平铺键是读侧证据判定表
// protocol.CacheReadKeys 的 openai 族键;写侧各方言为结构化字段,不消费该表)。
func (o *OpenAI) NormalizeUsage(raw json.RawMessage) (protocol.Usage, error) {
	var raw_ openAIUsage
	if err := json.Unmarshal(raw, &raw_); err != nil {
		return protocol.Usage{}, fmt.Errorf("adapter: 解析上游 usage: %w", err)
	}
	cached := raw_.PromptDetails.CachedTokens
	if cached == 0 {
		cached = raw_.CachedTokens
	}
	reasoning := raw_.CompletionDetails.ReasoningTokens
	if reasoning == 0 {
		reasoning = raw_.ReasoningTokens
	}
	return protocol.Usage{
		PromptTokens:     raw_.PromptTokens,
		CompletionTokens: raw_.CompletionTokens,
		ReasoningTokens:  reasoning,
		CachedTokens:     cached,
	}, nil
}

// PrepareEmbeddings 构造 /embeddings 请求，并改写 model 字段。
func (o *OpenAI) PrepareEmbeddings(in *protocol.EmbeddingRequest, upstreamModel, apiKey string) (*Outbound, error) {
	body, err := protocol.RewriteModel(in.Raw, upstreamModel)
	if err != nil {
		return nil, fmt.Errorf("adapter: 改写 embeddings body: %w", err)
	}
	h := http.Header{}
	h.Set("Content-Type", "application/json")
	h.Set("Authorization", "Bearer "+apiKey)
	return &Outbound{
		URL:    strings.TrimRight(o.baseURL, "/") + "/embeddings",
		Header: h,
		Body:   body,
	}, nil
}

// SupportsMultimodalEmbeddings 仅支持显式声明原生 URL 的已核对模型快照。
func (o *OpenAI) SupportsMultimodalEmbeddings(upstreamModel string) bool {
	if o.nativeMultimodalEmbeddingURL == "" {
		return false
	}
	switch upstreamModel {
	case "qwen3-vl-embedding", "tongyi-embedding-vision-flash":
		return true
	default:
		return false
	}
}

// PrepareMultimodalEmbeddings 构造原生多模态向量请求，只原位替换顶层 model。
func (o *OpenAI) PrepareMultimodalEmbeddings(
	in *protocol.MultimodalEmbeddingRequest, upstreamModel, apiKey string,
) (*Outbound, error) {
	if !o.SupportsMultimodalEmbeddings(upstreamModel) {
		return nil, fmt.Errorf("adapter: 未配置原生多模态向量 endpoint")
	}
	body, err := protocol.RewriteModelInPlace(in.Raw, upstreamModel)
	if err != nil {
		return nil, fmt.Errorf("adapter: 改写原生多模态向量 body: %w", err)
	}
	h := http.Header{}
	h.Set("Content-Type", "application/json")
	h.Set("Authorization", "Bearer "+apiKey)
	return &Outbound{URL: o.nativeMultimodalEmbeddingURL, Header: h, Body: body}, nil
}

// RewriteResponse 原样返回响应体，并提取 usage。
func (o *OpenAI) RewriteResponse(body []byte) ([]byte, json.RawMessage, error) {
	var resp struct {
		Usage json.RawMessage `json:"usage"`
	}
	if err := json.Unmarshal(body, &resp); err != nil {
		return nil, nil, fmt.Errorf("adapter: 解析非流式响应: %w", err)
	}
	return body, resp.Usage, nil
}

// StreamEvent 不改写事件内容，passthrough 恒为原字节，meta 供首 token 判定与计量。
func (o *OpenAI) StreamEvent(data []byte) ([]byte, EventMeta, error) {
	trimmed := strings.TrimSpace(string(data))
	if trimmed == "[DONE]" {
		return data, EventMeta{IsDone: true}, nil
	}
	if protocol.IsSSEHeartbeat(data) {
		// 空 data 或纯注释事件是 SSE 心跳，对客户端不可见也不报错；若按解析失败处理，
		// 合法心跳会被误判为上游断流，长流在心跳点被随机切断
		return nil, EventMeta{}, nil
	}
	chunk, err := protocol.ParseStreamChunk(data)
	if err != nil {
		return nil, EventMeta{}, fmt.Errorf("adapter: 解析 SSE 帧: %w", err)
	}
	return data, EventMeta{
		HasContent: chunk.HasContent(),
		// 帧携带 usage 即视为 usage 帧；Doubao 等供应商挂在 choices 非空的 finish 帧上，
		// choices 为空的纯 usage 终帧同样命中
		IsUsage: chunk.Usage != nil,
	}, nil
}

// ---- 原生协议直通能力 ----

// NativeProto 返回 OpenAI Responses；native_responses 声明的门控由 proxy 判定。
func (o *OpenAI) NativeProto() protocol.InboundProtocol { return protocol.InboundResponses }

// PrepareNative 构造 <base>/responses 直通出站请求，仅改写 model 字段并注入 Bearer；
// native_responses 门控由 provider 配置决定，本方法只校验入站协议匹配。
func (o *OpenAI) PrepareNative(in *protocol.NativeRequest, upstreamModel, apiKey string) (*Outbound, error) {
	if in.Proto != protocol.InboundResponses {
		return nil, fmt.Errorf("adapter: 基座直通仅服务 responses 入站,得到 %q", in.Proto)
	}
	body, err := protocol.RewriteModelInPlace(in.Raw, upstreamModel)
	if err != nil {
		return nil, fmt.Errorf("adapter: 直通 model 改写: %w", err)
	}
	h := http.Header{}
	h.Set("Content-Type", "application/json")
	h.Set("Authorization", "Bearer "+apiKey)
	return &Outbound{URL: strings.TrimRight(o.baseURL, "/") + "/responses", Header: h, Body: body}, nil
}

// responsesStreamEvent 是 Responses SSE 事件的最小解析形态，未知事件类型前向兼容、对计量不可见。
type responsesStreamEvent struct {
	Type     string `json:"type"`
	Delta    string `json:"delta"`
	ItemID   string `json:"item_id"`
	Response struct {
		ID    string          `json:"id"`
		Usage json.RawMessage `json:"usage"`
	} `json:"response"`
}

// NativeStreamEvent 解析 Responses SSE 事件产出内部 chunk 供计量使用，客户端恒收上游原字节。
// delta 产出内容 chunk；completed 与 incomplete 终帧携带 finish_reason 与原生 usage；failed 报错。
func (o *OpenAI) NativeStreamEvent(data []byte) ([]byte, EventMeta, error) {
	trimmed := strings.TrimSpace(string(data))
	if trimmed == "" || strings.HasPrefix(trimmed, ":") {
		return nil, EventMeta{}, nil // 心跳/注释帧，不可见
	}
	var ev responsesStreamEvent
	if err := json.Unmarshal(data, &ev); err != nil {
		return nil, EventMeta{}, fmt.Errorf("adapter: 解析 responses 事件: %w", err)
	}
	return nativeStreamEventOf(ev)
}

// nativeStreamEventOf 按事件类型分派内部 chunk 构造，未知类型前向兼容。
func nativeStreamEventOf(ev responsesStreamEvent) ([]byte, EventMeta, error) {
	switch ev.Type {
	case "response.output_text.delta":
		if ev.Delta == "" {
			return nil, EventMeta{}, nil
		}
		return chunkBytes2(responsesContentChunk(ev.Delta)), EventMeta{HasContent: true}, nil
	case "response.function_call_arguments.delta":
		if ev.Delta == "" {
			return nil, EventMeta{}, nil
		}
		// 参数增量按 item_id 透传进内部 chunk，计量仅累计字节数，不消费 index
		return chunkBytes2(responsesArgumentsChunk(ev.Delta)), EventMeta{HasContent: true}, nil
	case "response.completed":
		payload, meta := responsesTerminalChunk(ev, "stop")
		return payload, meta, nil
	case "response.incomplete":
		payload, meta := responsesTerminalChunk(ev, "length")
		return payload, meta, nil
	case "response.failed", "error":
		return nil, EventMeta{}, fmt.Errorf("adapter: responses 流内失败事件 %q", ev.Type)
	default:
		// created/in_progress/output_item.*/content_part.* 等事件对计量不可见，前向兼容
		return nil, EventMeta{}, nil
	}
}

// responsesContentChunk 文本增量 → 内部 chunk 字面量。
func responsesContentChunk(delta string) string {
	return `{"choices":[{"index":0,"delta":{"content":` + MustJSON(delta) + `}}]}`
}

// responsesArgumentsChunk 工具参数增量 → 内部 chunk 字面量。
func responsesArgumentsChunk(delta string) string {
	return `{"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"arguments":` +
		MustJSON(delta) + `}}]}}]}`
}

// responsesTerminalChunk completed/incomplete 终帧 → 带 finish_reason 的内部 chunk，
// 上游 usage 存在（含 null 判定）时附带并以 IsUsage 标记。
func responsesTerminalChunk(ev responsesStreamEvent, finishReason string) ([]byte, EventMeta) {
	hasUsage := len(ev.Response.Usage) > 0 && string(ev.Response.Usage) != "null"
	b := `{"choices":[{"index":0,"delta":{},"finish_reason":"` + finishReason + `"}]`
	if hasUsage {
		b += `,"usage":` + string(ev.Response.Usage)
	}
	return chunkBytes2(b + `}`), EventMeta{IsUsage: hasUsage, IsDone: true}
}

// responsesUsageForm 是 Responses usage 的原生形态。
type responsesUsageForm struct {
	InputTokens        int64 `json:"input_tokens"`
	OutputTokens       int64 `json:"output_tokens"`
	InputTokensDetails struct {
		CachedTokens int64 `json:"cached_tokens"`
	} `json:"input_tokens_details"`
	OutputTokensDetails struct {
		ReasoningTokens int64 `json:"reasoning_tokens"`
	} `json:"output_tokens_details"`
}

// NormalizeNativeUsage 将 Responses usage 转为统一形态，与 chat 路径计量口径一致：
// reasoning 是 output 的子集，只计入细节，不与 output 相加。
func (o *OpenAI) NormalizeNativeUsage(raw json.RawMessage) (protocol.Usage, error) {
	var f responsesUsageForm
	if err := json.Unmarshal(raw, &f); err != nil {
		return protocol.Usage{}, fmt.Errorf("adapter: 解析 responses usage: %w", err)
	}
	return protocol.Usage{
		PromptTokens:     f.InputTokens,
		CompletionTokens: f.OutputTokens,
		CachedTokens:     f.InputTokensDetails.CachedTokens,
		ReasoningTokens:  f.OutputTokensDetails.ReasoningTokens,
	}, nil
}

// PrepareNativeFetch 构造 <base>/responses/{id} 的读删代理请求，无请求体，Bearer 鉴权。
// verb 为 HTTP 动词字面量（GET|DELETE），经 http.NewRequest 透传，非这两种动词由调用方拒绝。
func (o *OpenAI) PrepareNativeFetch(verb, respID, apiKey string) (*Outbound, error) {
	h := http.Header{}
	h.Set("Authorization", "Bearer "+apiKey)
	return &Outbound{
		URL:    strings.TrimRight(o.baseURL, "/") + "/responses/" + url.PathEscape(respID),
		Header: h,
	}, nil
}

// chunkBytes2 极小封装：空 payload 归零字节，调用方跳过写出。
func chunkBytes2(payload string) []byte {
	if payload == "" {
		return nil
	}
	return []byte(payload)
}

// MustJSON 值 → JSON 字面量，序列化失败返回 null：构造的都是可控 wire 形态
// （字符串/数值/结构），失败即程序错误，null 让下游显式可见而非静默吞形。
// 曾三写(adapter 两份 + bridge 一份,以「避免引依赖」为由互相手抄——bridge 本就
// import adapter,理由不成立),收敛于此;protocol 只依赖 stdlib,自带一份不反向。
func MustJSON(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		return "null"
	}
	return string(b)
}

// PrepareImages 原位改写模型，其余参数与响应形态由调用方和上游决定。
func (o *OpenAI) PrepareImages(in *protocol.ImageRequest, upstreamModel, apiKey string) (*Outbound, error) {
	body, err := protocol.RewriteModel(in.Raw, upstreamModel)
	if err != nil {
		return nil, err
	}
	h := http.Header{}
	h.Set("Content-Type", "application/json")
	h.Set("Authorization", "Bearer "+apiKey)
	return &Outbound{URL: strings.TrimRight(o.baseURL, "/") + "/images/generations", Header: h, Body: body}, nil
}
