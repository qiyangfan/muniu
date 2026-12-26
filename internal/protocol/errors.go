// 统一出站错误信封形态与 HTTP 状态映射。
package protocol

import (
	"encoding/json"
	"net/http"
)

// 信封 error.type 的取值常量。
const (
	TypeBadRequest    = "bad_request"
	TypeAuthFailed    = "auth_failed"
	TypeQuotaExceeded = "quota_exceeded"
	TypeForbidden     = "forbidden" // 访问拒绝，key 级模型白名单等治理语义，与 400 的请求畸形可区分
	TypeRateLimited   = "rate_limited"
	TypeNotFound      = "not_found"
	TypeUnavailable   = "unavailable" // 上游健康熔断期(503):渠道被收缩出候选域且无其余候选
	TypeTimeout       = "timeout"
	TypeUpstreamError = "upstream_error"
	TypeInternal      = "internal"
)

// ErrorEnvelope 对外错误信封：唯一合法形态，message 不得裸露顶层。
type ErrorEnvelope struct {
	Error ErrorBody `json:"error"`
}

// ErrorBody 信封载荷：用户可读 message 中文优先，机器码 code 为 snake_case。
type ErrorBody struct {
	Message   string `json:"message"`
	Type      string `json:"type"`
	Code      string `json:"code"`
	RequestID string `json:"request_id,omitempty"`
}

// NewErrorEnvelope 构造信封；type 取上方 Type* 常量。
func NewErrorEnvelope(typ, code, message, requestID string) *ErrorEnvelope {
	return &ErrorEnvelope{Error: ErrorBody{
		Message:   message,
		Type:      typ,
		Code:      code,
		RequestID: requestID,
	}}
}

// statusByType 错误类型到 HTTP 状态的映射表，禁止散落硬编码。
var statusByType = map[string]int{
	TypeBadRequest:    400,
	TypeAuthFailed:    401,
	TypeQuotaExceeded: 402,
	TypeForbidden:     403,
	TypeRateLimited:   429,
	TypeNotFound:      404,
	TypeUnavailable:   503,
	TypeTimeout:       504,
	TypeUpstreamError: 502,
	TypeInternal:      500,
}

// StatusForType 返回错误类型对应的 HTTP 状态；未知类型按 internal(500) 兜底。
func StatusForType(typ string) int {
	if s, ok := statusByType[typ]; ok {
		return s
	}
	return 500
}

// WriteError 信封写出单源：「Set Content-Type → WriteHeader → json.Encode」三行样板
// 曾在各 handler 包逐份手抄（ratelimit/auth/server/serviceapi 等），信封加字段时需逐处
// 同步，漏一处即信封口径分裂；写出是 DTO 与状态映射的自然延伸，不新增依赖方向。
// 特殊响应头（Retry-After、Cache-Control 等）由调用方在调用前自设。
func WriteError(w http.ResponseWriter, status int, typ, code, msg, requestID string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(NewErrorEnvelope(typ, code, msg, requestID))
}
