// 入站协议标签与边缘翻译双形态结果：canonical 承载治理、缓存指纹、计量与插件等控制面语义，
// 原始体仅供同构直通保真出站，不携带控制面语义。翻译失败二分：Fatal 为结构性非法，恒 400，
// 与直通无关；Ineligible 为不可翻译内容的失格标记，直通候选可服务，翻译路径需要时升格 400。
package protocol

import (
	"encoding/json"
	"errors"
)

// InboundProtocol 入站协议标签，直通路径判定载体，随请求传入管道。
type InboundProtocol string

// 入站协议标签值域：chat 无直通增益，messages/responses/gemini 具同构直通语义。
const (
	InboundChat      InboundProtocol = "chat" // 原生 chat，基座本就透传，无直通增益
	InboundMessages  InboundProtocol = "messages"
	InboundResponses InboundProtocol = "responses"
	InboundGemini    InboundProtocol = "gemini" // 同构直通 lane；流式方法在 URL 后缀，亲和范围/oauth 收窄判定同源消费
)

// TranslationResult 边缘翻译结果双形态。不变式：Chat != nil ⇔ Fatal == nil ∧ Ineligible == nil。
type TranslationResult struct {
	Chat       *ChatRequest    // canonical 控制面请求；失格时 nil
	Raw        []byte          // 客户端原始请求体，逐字节引用，零改写
	Proto      InboundProtocol // 入站协议标签
	Model      string          // 路由别名，失格时经轻量解析仍可得
	Stream     bool
	PrevID     string // responses 专用 previous_response_id，有状态粘性路由载体；翻译层只提取不拒绝，拒绝语义在 proxy 路径决策
	Fatal      error  // 结构性非法，恒 400，行为与直通无关
	Ineligible error  // 失格标记：翻译不可服务而直通可服务，换道落翻译候选时升格 400
}

// TranslateMessagesRequestEx Anthropic Messages 入站双形态翻译。
func TranslateMessagesRequestEx(body []byte) *TranslationResult {
	res := &TranslationResult{Raw: body, Proto: InboundMessages}
	req, err := translateMessagesRequest(body)
	switch {
	case err == nil:
		res.Chat, res.Model, res.Stream = req, req.Model, req.Stream
	case isIneligible(err, CodeContentBlockUnsupported):
		res.Ineligible = err
		res.Model, res.Stream = lightRouting(body)
	default:
		res.Fatal = err
	}
	return res
}

// TranslateResponsesRequestEx Responses 入站双形态翻译。
// previous_response_id 在此仅提取不拒绝，原生 lane 的有状态粘性路由判定在 proxy 路径决策；
// background 维持 Fatal。
func TranslateResponsesRequestEx(body []byte) *TranslationResult {
	res := &TranslationResult{Raw: body, Proto: InboundResponses}
	req, prevID, err := translateResponsesRequest(body)
	switch {
	case err == nil:
		res.Chat, res.Model, res.Stream = req, req.Model, req.Stream
		res.PrevID = prevID
	case isIneligible(err, CodeInputItemUnsupported):
		res.Ineligible = err
		res.Model, res.Stream = lightRouting(body)
		res.PrevID = lightPrevID(body)
	default:
		res.Fatal = err
	}
	return res
}

// NativeRequest 直通出站入参：客户端原始请求体与入站协议标签。
// 适配器按标签选原生端点；Raw 仅允许经 RewriteModelInPlace 做 model 字段原位替换。
// Stream 供流式语义不在请求体内、而由端点（URL 方法后缀）承载的协议消费，如 gemini。
type NativeRequest struct {
	Proto  InboundProtocol
	Raw    []byte
	Stream bool
}

// UnsupportedError 入站翻译「不支持/失格」错误的公共判型接口：三协议错误类型统一暴露
// 机器码，失格判定不再按错误类型分裂；Gemini 的 Status 字段仅承载错误信封形态，不入接口。
type UnsupportedError interface {
	error
	// UnsupportedCode 返回 snake_case 机器码，信封 code 与失格判定共用。
	UnsupportedCode() string
}

// 编译期判型：三类型即接口全值域。
var (
	_ UnsupportedError = (*ResponsesUnsupportedError)(nil)
	_ UnsupportedError = (*MessagesUnsupportedError)(nil)
	_ UnsupportedError = (*GeminiUnsupportedError)(nil)
)

// isIneligible 机器码级失格判定，基于 UnsupportedError 接口单谓词(曾按 responses/messages
// 与 gemini 两条类型分支分裂)：内容部件类失格码即直通可服务。
func isIneligible(err error, code string) bool {
	var ue UnsupportedError
	return errors.As(err, &ue) && ue.UnsupportedCode() == code
}

// lightRouting 失格请求的轻量路由解析，取 model 与 stream；canonical 不可得但路由仍需。
func lightRouting(body []byte) (model string, stream bool) {
	var probe struct {
		Model  string `json:"model"`
		Stream bool   `json:"stream"`
	}
	if json.Unmarshal(body, &probe) == nil {
		return probe.Model, probe.Stream
	}
	return "", false
}

// lightPrevID 失格状态请求的轻量 previous_response_id 提取。
func lightPrevID(body []byte) string {
	var probe struct {
		PreviousResponseID string `json:"previous_response_id"`
	}
	if json.Unmarshal(body, &probe) == nil {
		return probe.PreviousResponseID
	}
	return ""
}
