// Gemini generateContent 请求转换为规范 chat 请求，响应和流事件再转换为 Gemini 形态。
// 不支持的请求通过 GeminiUnsupportedError 返回机器码。
package protocol

import (
	"encoding/json"
	"fmt"
	"strings"
)

// Gemini 翻译失败的机器码。
const (
	CodeGeminiContentPartUnsupported  = "content_part_unsupported"
	CodeGeminiStreamFormUnsupported   = "stream_form_unsupported"
	CodeGeminiInputInvalid            = "input_invalid"
	CodeGeminiModelNotFound           = "model_not_found"
	CodeGeminiToolUnsupported         = "tool_unsupported"
	CodeGeminiPreviousIDNotApplicable = "previous_id_not_applicable"
)

// GeminiUnsupportedError 表示请求包含不支持或无效的内容。
type GeminiUnsupportedError struct {
	Code   string // 机器码，muniu 追责口径
	Status string // Gemini status 字面量，如 INVALID_ARGUMENT，由 SDK 消费
}

func (e *GeminiUnsupportedError) Error() string { return "gemini: " + e.Code }

// UnsupportedCode 机器码,失格判定经 UnsupportedError 接口统一取码。
func (e *GeminiUnsupportedError) UnsupportedCode() string { return e.Code }

func geminiInvalid() *GeminiUnsupportedError {
	return &GeminiUnsupportedError{Code: CodeGeminiInputInvalid, Status: "INVALID_ARGUMENT"}
}

// ---- 入站请求侧 DTO ----

// geminiPartFunctionCall / geminiPartFunctionResponse 独立命名以复用部件翻译辅助函数。
type geminiPartFunctionCall struct {
	Name string          `json:"name"`
	Args json.RawMessage `json:"args"`
}

type geminiPartFunctionResponse struct {
	Name     string          `json:"name"`
	Response json.RawMessage `json:"response"`
}

type geminiPart struct {
	Text       string `json:"text"`
	Thought    bool   `json:"thought"`
	InlineData *struct {
		MimeType string `json:"mimeType"`
		Data     string `json:"data"`
	} `json:"inlineData"`
	FileData *struct {
		MimeType string `json:"mimeType"`
		FileUri  string `json:"fileUri"`
	} `json:"fileData"`
	FunctionCall     *geminiPartFunctionCall     `json:"functionCall"`
	FunctionResponse *geminiPartFunctionResponse `json:"functionResponse"`
}

type geminiContent struct {
	Role  string       `json:"role"` // user | model
	Parts []geminiPart `json:"parts"`
}

type geminiTool struct {
	FunctionDeclarations []struct {
		Name        string          `json:"name"`
		Description string          `json:"description"`
		Parameters  json.RawMessage `json:"parameters"`
	} `json:"functionDeclarations"`
}

type geminiGenConfig struct {
	Temperature     *float64 `json:"temperature"`
	TopP            *float64 `json:"topP"`
	TopK            *float64 `json:"topK"`
	MaxOutputTokens *int64   `json:"maxOutputTokens"`
	StopSequences   []string `json:"stopSequences"`
}

type geminiRequest struct {
	Contents          []geminiContent `json:"contents"`
	SystemInstruction json.RawMessage `json:"systemInstruction"` // 字符串或 {parts:[...]} 两形态
	Tools             []geminiTool    `json:"tools"`
	ToolConfig        json.RawMessage `json:"toolConfig"` // {functionCallingConfig:{mode,allowedFunctionNames}}
	GenerationConfig  geminiGenConfig `json:"generationConfig"`
}

// TranslateGeminiRequestEx Gemini 入站双形态翻译：原始体逐字节保留 + 失格标记。
// content_part_unsupported（fileData、音频/视频、system 非文本部件）直通可服务，标 Ineligible；
// 结构性非法维持 Fatal，行为与直通无关。
func TranslateGeminiRequestEx(pathModel string, body []byte, stream bool) *TranslationResult {
	res := &TranslationResult{Raw: body, Proto: InboundGemini, Model: pathModel, Stream: stream}
	req, err := TranslateGeminiRequest(pathModel, body, stream)
	switch {
	case err == nil:
		res.Chat = req
	case isIneligible(err, CodeGeminiContentPartUnsupported):
		res.Ineligible = err
	default:
		res.Fatal = err
	}
	return res
}

// TranslateGeminiRequest 将 generateContent 请求转换为规范 chat 请求；模型名来自路径，流式模式由端点决定。
func TranslateGeminiRequest(pathModel string, body []byte, stream bool) (*ChatRequest, error) {
	if pathModel == "" {
		return nil, geminiInvalid()
	}
	var gr geminiRequest
	if err := json.Unmarshal(body, &gr); err != nil {
		return nil, geminiInvalid()
	}
	if len(gr.Contents) == 0 {
		return nil, geminiInvalid()
	}

	msgs, err := geminiMessagesToChat(gr)
	if err != nil {
		return nil, err
	}
	// 空串表示不写 tool_choice（无 toolConfig、或 mode 未声明不映射）
	toolChoice, err := geminiToolChoiceToChat(gr.ToolConfig)
	if err != nil {
		return nil, err
	}
	tools, err := geminiToolsToChat(gr.Tools)
	if err != nil {
		return nil, err
	}

	// canonical 组装单源 canonicalBuilder：字段序 = stream → temperature → top_p → top_k →
	// max_tokens → stop → tools → tool_choice，即 wire 契约。
	cb := &canonicalBuilder{}
	cb.open(pathModel)
	cb.writeMessages(msgs)
	cb.writeSampling(samplingFields{
		stream:      stream,
		maxTokens:   gr.GenerationConfig.MaxOutputTokens,
		temperature: gr.GenerationConfig.Temperature,
		topP:        gr.GenerationConfig.TopP,
		topK:        gr.GenerationConfig.TopK,
		stop:        gr.GenerationConfig.StopSequences,
	})
	cb.writeRawField("tools", tools)
	cb.writeRawField("tool_choice", toolChoice)

	// canonical JSON 经既有解析器回填 typed 字段，避免两套解析。
	return ParseChatRequest(cb.finish())
}

// geminiToolChoiceToChat toolConfig → chat tool_choice 字面量；缺省或未声明 mode 时返回空串。
func geminiToolChoiceToChat(raw json.RawMessage) (string, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return "", nil
	}
	return translateGeminiToolConfig(raw)
}

// geminiMessagesToChat 展开为「system 消息 + 逐 content 翻译」的 chat 消息片段列表，元素为 JSON 字面量。
func geminiMessagesToChat(gr geminiRequest) ([]string, error) {
	var msgs []string
	// systemInstruction：字符串快捷形态或 {parts:[...]} 块形态 → 单条 system 消息
	if len(gr.SystemInstruction) > 0 && string(gr.SystemInstruction) != "null" {
		sys, err := geminiSystemToText(gr.SystemInstruction)
		if err != nil {
			return nil, err
		}
		if sys != "" {
			msgs = append(msgs, `{"role":"system","content":`+string(mustJSON(sys))+`}`)
		}
	}
	// functionCall 合成 id：同名调用按序去重，并行同名调用的 id 配对为已知限制
	callSeq := map[string]int{}
	lastCallID := map[string]string{}
	for i := range gr.Contents {
		c := &gr.Contents[i]
		role := ""
		switch c.Role {
		case "user":
			role = "user"
		case "model":
			role = "assistant"
		default:
			return nil, geminiInvalid()
		}
		out, err := geminiPartsToChat(role, c.Parts, callSeq, lastCallID)
		if err != nil {
			return nil, err
		}
		msgs = append(msgs, out...)
	}
	return msgs, nil
}

// geminiToolsToChat 工具声明 → chat function 数组字面量；无有效声明时返回空串。
// 编码单源 chatToolsJSON(canonical.go),Gemini 侧差异仅在源 DTO 与参数解码错误归类。
func geminiToolsToChat(tools []geminiTool) (string, error) {
	var decls []toolDecl
	for _, tl := range tools {
		for _, fd := range tl.FunctionDeclarations {
			d := toolDecl{Name: fd.Name, Description: fd.Description}
			if len(fd.Parameters) > 0 && string(fd.Parameters) != "null" {
				var schema any
				if json.Unmarshal(fd.Parameters, &schema) != nil {
					return "", geminiInvalid()
				}
				d.Parameters, d.HasParams = schema, true
			}
			decls = append(decls, d)
		}
	}
	return chatToolsJSON(decls), nil
}

// geminiSystemToText systemInstruction → 文本，接受字符串快捷形态或 text 部件块。
func geminiSystemToText(raw json.RawMessage) (string, error) {
	if s, ok := rawJSONString(raw); ok {
		return s, nil
	}
	var wrapper struct {
		Parts []geminiPart `json:"parts"`
	}
	if json.Unmarshal(raw, &wrapper) != nil {
		return "", geminiInvalid()
	}
	var parts []string
	for _, p := range wrapper.Parts {
		if p.Text == "" {
			return "", &GeminiUnsupportedError{Code: CodeGeminiContentPartUnsupported, Status: "INVALID_ARGUMENT"}
		}
		parts = append(parts, p.Text)
	}
	return strings.Join(parts, "\n"), nil
}

// geminiPartsToChat 单 content 的 parts → 0..n 条 chat 消息：
//   - 纯 text 与 inlineData image → 同角色消息，多模态经 image_url data URL 承载；
//   - assistant 的 functionCall → assistant(tool_calls) 消息，id 按名合成、同名按序去重；
//   - user 的 functionResponse → role:tool 消息，tool_call_id 回指同名最近的 functionCall。
func geminiPartsToChat(
	role string, parts []geminiPart, callSeq map[string]int, lastCallID map[string]string,
) ([]string, error) {
	acc := &geminiPartsAcc{partAcc: partAcc{role: role}}
	for _, p := range parts {
		// 按部件字段顺序处理：text 与 inlineData 可并存于同一部件，函数部件互斥；
		// thought 请求部件丢弃（映射表契约：签名回传语义不成立），不并正文避免多计 token 与污染上下文
		if p.Text != "" && !p.Thought {
			acc.addText(p.Text)
		}
		if p.InlineData != nil {
			if !strings.HasPrefix(p.InlineData.MimeType, "image/") {
				return nil, &GeminiUnsupportedError{Code: CodeGeminiContentPartUnsupported, Status: "INVALID_ARGUMENT"}
			}
			acc.imageURLs = append(acc.imageURLs, "data:"+p.InlineData.MimeType+";base64,"+p.InlineData.Data)
		}
		if p.FileData != nil {
			return nil, &GeminiUnsupportedError{Code: CodeGeminiContentPartUnsupported, Status: "INVALID_ARGUMENT"}
		}
		if p.FunctionCall != nil {
			acc.flushText()
			acc.toolCalls = append(acc.toolCalls, geminiFunctionCallToChat(p.FunctionCall, callSeq, lastCallID))
		}
		if p.FunctionResponse != nil {
			acc.flushText()
			out, err := geminiFunctionResponseToChat(p.FunctionResponse, lastCallID)
			if err != nil {
				return nil, err
			}
			acc.msgs = append(acc.msgs, out)
		}
	}
	return acc.done(), nil
}

// geminiPartsAcc 单 content 的 parts 翻译累积态：在共享基座 partAcc(canonical.go) 上
// 扩展多模态 inlineData 部件，flushText 覆写为「有图片升格 image_url 数组形态」。
type geminiPartsAcc struct {
	partAcc
	imageURLs []string
}

// flushText 覆写基线：无图片走纯文本换行合并；有图片时 content 升格为多模态数组，
// 文本部件以 text 形态并入，data URL 由 inlineData 合成。
func (a *geminiPartsAcc) flushText() {
	if len(a.imageURLs) == 0 {
		a.flushPlainText()
		return
	}
	content := `[`
	for i, u := range a.imageURLs {
		if i > 0 {
			content += `,`
		}
		content += `{"type":"image_url","image_url":{"url":` + string(mustJSON(u)) + `}}`
	}
	if len(a.textParts) > 0 {
		content += `,{"type":"text","text":` + string(mustJSON(strings.Join(a.textParts, "\n"))) + `}`
	}
	content += `]`
	a.msgs = append(a.msgs, `{"role":`+string(mustJSON(a.role))+`,"content":`+content+`}`)
	a.textParts, a.imageURLs = nil, nil
}

// done 收束：见 accDone(canonical.go)，flush 递入覆写后的 flushText。
func (a *geminiPartsAcc) done() []string {
	return accDone(&a.partAcc, a.flushText)
}

// geminiFunctionCallToChat functionCall → chat tool_calls 元素字面量，并按名登记 id 供 response 回指。
func geminiFunctionCallToChat(fc *geminiPartFunctionCall, callSeq map[string]int, lastCallID map[string]string) string {
	args := "{}"
	if len(fc.Args) > 0 && string(fc.Args) != "null" {
		args = string(fc.Args)
	}
	name := fc.Name
	callSeq[name]++
	id := "call_" + name
	if callSeq[name] > 1 {
		id = fmt.Sprintf("%s_%d", id, callSeq[name])
	}
	lastCallID[name] = id
	return chatToolCallJSON(id, name, args)
}

// geminiFunctionResponseToChat functionResponse → role:tool 消息字面量；response 先于 call 属非法序列。
func geminiFunctionResponseToChat(fr *geminiPartFunctionResponse, lastCallID map[string]string) (string, error) {
	id, ok := lastCallID[fr.Name]
	if !ok {
		return "", geminiInvalid()
	}
	content := "{}"
	if len(fr.Response) > 0 && string(fr.Response) != "null" {
		content = string(fr.Response)
	}
	return chatToolMessageJSON(id, content), nil
}

// translateGeminiToolConfig functionCallingConfig.mode → chat tool_choice，完整映射含 NONE；
// 枚举经 geminiToolModeToChat 单源表(wiremap.go)。allowedFunctionNames 单元素 → 具名形态
// (与出站具名→单元素名单互为镜像)；多元素或无 mode 无名单 → 静默丢弃。
func translateGeminiToolConfig(raw json.RawMessage) (string, error) {
	var cfg struct {
		FunctionCallingConfig struct {
			Mode                 string   `json:"mode"`
			AllowedFunctionNames []string `json:"allowedFunctionNames"`
		} `json:"functionCallingConfig"`
	}
	if json.Unmarshal(raw, &cfg) != nil {
		return "", geminiInvalid()
	}
	switch cfg.FunctionCallingConfig.Mode {
	case "":
		return "", nil // 未声明 mode，不映射，保持上游缺省行为
	case "ANY":
		if len(cfg.FunctionCallingConfig.AllowedFunctionNames) == 1 {
			name := string(mustJSON(cfg.FunctionCallingConfig.AllowedFunctionNames[0]))
			return `{"type":"function","function":{"name":` + name + `}}`, nil
		}
		return `"` + geminiToolModeToChat["ANY"] + `"`, nil
	default:
		v, ok := geminiToolModeToChat[cfg.FunctionCallingConfig.Mode]
		if !ok {
			return "", geminiInvalid()
		}
		return `"` + v + `"`, nil
	}
}

// ---- 响应侧映射：canonical chat → Gemini 形态 ----

// GenerateContentResponseFromChat 非流式：chat.completion → GenerateContentResponse。
// reasoning_content → thought 部件，仅展示用，签名回传语义不成立；
// tool_calls → functionCall 部件，args 反序列化为对象形态。
func GenerateContentResponseFromChat(chatBody []byte, modelVersion string) ([]byte, error) {
	var chat struct {
		Choices []struct {
			Message      geminiChoiceMessage `json:"message"`
			FinishReason string              `json:"finish_reason"`
		} `json:"choices"`
		Usage *Usage `json:"usage"`
	}
	if err := json.Unmarshal(chatBody, &chat); err != nil {
		return nil, err
	}
	var parts []map[string]any
	finish := ""
	if len(chat.Choices) > 0 {
		ch := chat.Choices[0]
		finish = ch.FinishReason
		parts = chatMessageToGeminiParts(ch.Message)
	}
	candidate := map[string]any{
		"content":      map[string]any{"parts": parts, "role": "model"},
		"finishReason": GeminiFinishReasonFromChat(finish),
		"index":        0,
	}
	resp := map[string]any{
		"candidates":   []any{candidate},
		"modelVersion": modelVersion,
	}
	if chat.Usage != nil {
		resp["usageMetadata"] = geminiUsage(map[string]int64{
			"prompt": chat.Usage.PromptTokens, "completion": chat.Usage.CompletionTokens,
			"cached": chat.Usage.CachedTokens, "thoughts": chat.Usage.ReasoningTokens,
		})
	}
	return json.Marshal(resp)
}

// geminiChoiceMessage 是 GenerateContentResponseFromChat 读取的上游 choice.message 子集。
type geminiChoiceMessage struct {
	Content          *string `json:"content"`
	ReasoningContent *string `json:"reasoning_content"`
	ToolCalls        []struct {
		Function struct {
			Name      string `json:"name"`
			Arguments string `json:"arguments"`
		} `json:"function"`
	} `json:"tool_calls"`
}

// chatMessageToGeminiParts chat 消息 → Gemini parts：thought、text 与 functionCall 按此序发射；
// arguments 非对象 JSON 或空串时 args 退化为空对象。
func chatMessageToGeminiParts(msg geminiChoiceMessage) []map[string]any {
	var parts []map[string]any
	if msg.ReasoningContent != nil && *msg.ReasoningContent != "" {
		parts = append(parts, map[string]any{"text": *msg.ReasoningContent, "thought": true})
	}
	if msg.Content != nil && *msg.Content != "" {
		parts = append(parts, map[string]any{"text": *msg.Content})
	}
	for _, tc := range msg.ToolCalls {
		var args any
		if json.Unmarshal([]byte(tc.Function.Arguments), &args) != nil || tc.Function.Arguments == "" {
			args = map[string]any{}
		}
		parts = append(parts, map[string]any{"functionCall": map[string]any{"name": tc.Function.Name, "args": args}})
	}
	return parts
}

// geminiUsage 统一口径 → usageMetadata，total=prompt+completion，cached/thoughts 非零才带。
func geminiUsage(u map[string]int64) map[string]any {
	out := map[string]any{
		"promptTokenCount":     u["prompt"],
		"candidatesTokenCount": u["completion"],
		"totalTokenCount":      u["prompt"] + u["completion"],
	}
	if u["cached"] > 0 {
		out["cachedContentTokenCount"] = u["cached"]
	}
	if u["thoughts"] > 0 {
		out["thoughtsTokenCount"] = u["thoughts"]
	}
	return out
}

// ---- 流式事件编码器：上游 OpenAI chunk → alt=sse Gemini 帧 ----

// GeminiStreamEncoder 把上游 OpenAI 形态 SSE 帧翻译为 Gemini 流帧。顺序不变式：
// 内容增量帧在前，携带 finishReason+usageMetadata 的终帧收尾；工具调用在收束帧一次性发出，
// Gemini functionCall 部件为完整对象，无增量形态。非并发安全，单请求单实例。
type GeminiStreamEncoder struct {
	streamEncoderBase // usage/done 单源 streambase.go；Feed 主循环不入骨架，差异见 Feed 注释
	modelVersion      string
	finish            string
	toolArgs          map[int]*strings.Builder
	toolNames         map[int]string
	toolOrder         []int
}

// NewGeminiStreamEncoder 构造；modelVersion 回显给客户端，展示用。
func NewGeminiStreamEncoder(modelVersion string) *GeminiStreamEncoder {
	return &GeminiStreamEncoder{
		modelVersion: modelVersion,
		toolArgs:     map[int]*strings.Builder{},
		toolNames:    map[int]string{},
	}
}

func (e *GeminiStreamEncoder) event(v map[string]any) []byte {
	b, _ := json.Marshal(v)
	return b
}

func (e *GeminiStreamEncoder) geminiDeltaFrame(parts []map[string]any) []byte {
	return e.event(map[string]any{"candidates": []any{map[string]any{
		"content": map[string]any{"parts": parts, "role": "model"}, "index": 0,
	}}})
}

// Feed 消费一帧上游 OpenAI chunk，返回待写的 Gemini 流帧，可空。
// choice-0 过滤与 usage 捕获单源 streambase.go；主循环不入 feedChunk 骨架——
// 工具收束帧全量发射、无 item 生命周期，且无首帧补发钩子。
func (e *GeminiStreamEncoder) Feed(chunk []byte) [][]byte {
	c, err := ParseStreamChunk(chunk)
	if err != nil {
		return nil
	}
	if e.done {
		// 与 responses/messages 编码器的时点差异：done 后直接丢弃而非吸收迟到 usage——
		// gemini 上游 usageMetadata 挂 finish 终帧，Feed 已在 done 前吸收，无独立迟到 usage 帧
		return nil
	}
	var out [][]byte
	for _, ch := range c.Choices {
		if !isLeadChoice(&ch) {
			continue // 仅映射首 choice，防御多 choice 合流错乱
		}
		if parts := geminiDeltaParts(&ch.Delta); len(parts) > 0 {
			out = append(out, e.geminiDeltaFrame(parts))
		}
		e.accumulateToolCalls(ch.Delta.ToolCalls)
		if ch.FinishReason != nil && *ch.FinishReason != "" {
			e.finish = *ch.FinishReason
		}
	}
	e.captureUsage(c)
	return out
}

// accumulateToolCalls 累积单 choice 的全部工具调用增量。
func (e *GeminiStreamEncoder) accumulateToolCalls(raws []json.RawMessage) {
	for _, raw := range raws {
		e.accumulateToolCall(raw)
	}
}

// geminiDeltaParts 单 choice 增量 → Gemini 部件：reasoning 在前为 thought，正文在后。
func geminiDeltaParts(d *Delta) []map[string]any {
	var parts []map[string]any
	if d.ReasoningContent != nil && *d.ReasoningContent != "" {
		parts = append(parts, map[string]any{"text": *d.ReasoningContent, "thought": true})
	}
	if d.Content != nil && *d.Content != "" {
		parts = append(parts, map[string]any{"text": *d.Content})
	}
	return parts
}

// accumulateToolCall 按内层 index 累积工具名与参数串；Gemini 无增量形态，收束时才成帧。
func (e *GeminiStreamEncoder) accumulateToolCall(raw json.RawMessage) {
	var tc ToolCallDelta
	_ = json.Unmarshal(raw, &tc)
	idx := 0
	if tc.Index != nil {
		idx = *tc.Index
	}
	if _, ok := e.toolArgs[idx]; !ok {
		e.toolArgs[idx] = &strings.Builder{}
		e.toolOrder = append(e.toolOrder, idx)
	}
	if tc.Function.Name != "" {
		e.toolNames[idx] = tc.Function.Name
	}
	_, _ = e.toolArgs[idx].WriteString(tc.Function.Arguments)
}

// flushToolCalls 收束的 functionCall → 独立帧，Gemini 以 STOP 收束工具调用。
func (e *GeminiStreamEncoder) flushToolCalls() [][]byte {
	if len(e.toolOrder) == 0 {
		return nil
	}
	var parts []map[string]any
	for _, idx := range e.toolOrder {
		name := e.toolNames[idx]
		var args any = map[string]any{}
		if raw := e.toolArgs[idx].String(); raw != "" {
			if json.Unmarshal([]byte(raw), &args) != nil {
				args = map[string]any{}
			}
		}
		parts = append(parts, map[string]any{"functionCall": map[string]any{"name": name, "args": args}})
	}
	e.toolOrder = nil
	return [][]byte{e.geminiDeltaFrame(parts)}
}

// Complete 终帧，携带 finishReason+usageMetadata，仅应调用一次。
func (e *GeminiStreamEncoder) Complete() [][]byte {
	var out [][]byte
	out = append(out, e.flushToolCalls()...)
	u := map[string]int64{}
	if e.usage != nil {
		u = map[string]int64{"prompt": e.usage.PromptTokens, "completion": e.usage.CompletionTokens,
			"cached": e.usage.CachedTokens, "thoughts": e.usage.ReasoningTokens}
	}
	e.done = true
	return append(out, e.event(map[string]any{
		"candidates": []any{map[string]any{
			"content": map[string]any{"parts": []any{}, "role": "model"},
			"index":   0, "finishReason": GeminiFinishReasonFromChat(e.finish),
		}},
		"usageMetadata": geminiUsage(u),
	}))
}

// Failed 流中失败：Gemini 错误信封帧，不伪造正常终帧。
func (e *GeminiStreamEncoder) Failed(message string) []byte {
	return e.event(map[string]any{"error": map[string]any{
		"code": 500, "message": message, "status": "INTERNAL",
	}})
}
