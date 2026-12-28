// 入站协议的 lane 成员规则单表:oauth 可达性、亲和参与、直通治理评估取 canonical、
// 原生 usage 键、直通响应转 canonical、惰性拒绝升格信封形态,六处散布分支收敛一处。
// chat 入站(nat 为空)不是协议成员规则,相关分支保留在各调用点。
// 行为逐点等价改造:每个表值与原 switch 分支有对照测试钉住(lane_caps_test.go)。
package proxy

import (
	"net/http"

	"github.com/solvela/muniu/internal/adapter"
	"github.com/solvela/muniu/internal/protocol"
)

// 原生响应 usage 键:gemini 为 usageMetadata,其余协议为 usage。
const (
	defaultUsageKey  = "usage"
	geminiUsageKey   = "usageMetadata"
	messagesUsageKey = "usage"
)

// laneCap 单协议的 lane 成员规则;零值=该协议无原生上下文参与(nativeResponses 等)。
type laneCap struct {
	// oauthReachable 该 lane 可达 oauth 订阅渠道(ADR oauth-subscription-lane:仅 chat/messages)。
	oauthReachable bool
	// affinity 参与会话缓存亲和(ADR-0020:仅 chat/messages 两条入站 lane)。
	affinity bool
	// governCanonical 直通治理评估取 canonical:gemini 采样参数在 generationConfig 嵌套且命名
	// 不同(maxOutputTokens/topK),原始体评估会让能力约束失效;其余协议维持原始体评估。
	governCanonical bool
	// nativeUsageKey 非流式原生响应的 usage 键。
	nativeUsageKey string
	// canonicalNative 直通响应转 canonical chat 形态(缓存双存的 canonical 侧);nil=不可转换。
	canonicalNative func(ad adapter.Adapter, body []byte) []byte
	// upgradeIneligible 惰性拒绝升格信封形态;nil=通用归一信封(writeError)。
	upgradeIneligible func(p *Proxy, w http.ResponseWriter, r *http.Request, nat *inboundNative)
}

// rewriteViaAdapter messages/gemini 共用的适配器翻译转换(响应侧 RewriteResponse)。
func rewriteViaAdapter(ad adapter.Adapter, body []byte) []byte {
	canonical, _, err := ad.RewriteResponse(body)
	if err != nil {
		return nil
	}
	return canonical
}

// laneCaps 入站协议 → lane 成员规则。空键是裸 chat 入站(laneFrom 零值):chat 不是
// 协议成员,但 oauth 收窄兜底与亲和范围判定共用本表,裸 chat 两条规则与 messages 同域。
var laneCaps = map[protocol.InboundProtocol]laneCap{
	protocol.InboundProtocol(""): {
		oauthReachable: true,
		affinity:       true,
	},
	protocol.InboundMessages: {
		oauthReachable: true,
		affinity:       true,
		nativeUsageKey: messagesUsageKey,
		canonicalNative: func(ad adapter.Adapter, body []byte) []byte {
			return rewriteViaAdapter(ad, body)
		},
		upgradeIneligible: func(p *Proxy, w http.ResponseWriter, _ *http.Request, nat *inboundNative) {
			writeMessagesError(w, http.StatusBadRequest, "invalid_request_error", nat.ineligMsg)
		},
	},
	protocol.InboundResponses: {
		nativeUsageKey: defaultUsageKey,
		canonicalNative: func(_ adapter.Adapter, body []byte) []byte {
			out, err := protocol.ChatFromResponsesObject(body)
			if err != nil {
				return nil
			}
			return out
		},
		// 升格走通用归一信封(nil),与旧 switch default 一致
	},
	protocol.InboundGemini: {
		nativeUsageKey:  geminiUsageKey,
		governCanonical: true,
		canonicalNative: func(ad adapter.Adapter, body []byte) []byte {
			return rewriteViaAdapter(ad, body)
		},
		upgradeIneligible: func(_ *Proxy, w http.ResponseWriter, _ *http.Request, nat *inboundNative) {
			writeGeminiError(w, http.StatusBadRequest, 400, nat.ineligMsg, "INVALID_ARGUMENT", nat.ineligCode)
		},
	},
}

// nativeUsageOf 按协议能力表从原生响应探测体中取 usage 原始值。
func nativeUsageOf(proto protocol.InboundProtocol, usage, usageMetadata []byte) []byte {
	if laneCaps[proto].nativeUsageKey == geminiUsageKey {
		return usageMetadata
	}
	return usage
}

// oauthSkippedLane oauth 收窄判定(oauth-subscription-lane 契约):oauth 渠道仅对
// 能力表标记可达的 lane 放行(responses/gemini 即跳过,上游零调用不计错误类)。
// nat 为空=chat 入站恒放行;laneFrom 兜底分支(gemini 委托管道但缺原生上下文)按表判定,
// 当前装配形态不可达,防御性保留。
func oauthSkippedLane(r *http.Request, nat *inboundNative, authModes map[string]string, provider string) bool {
	if authModes[provider] != adapter.AuthOAuth {
		return false
	}
	if nat != nil {
		return !laneCaps[nat.proto].oauthReachable
	}
	return !laneCaps[laneFrom(r)].oauthReachable
}
