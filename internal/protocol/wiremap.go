// M5 双向语义映射单源:入站出站两方向的 wire↔canonical 语义映射曾三对「注释互称镜像」
// 分居 protocol 与 adapter/bridge(无编译期联动,漂移靠人眼),收拢为协议层单源表,
// 适配侧薄委托。映射级回环单测见 wiremap_test.go,表值改动会在该测试显红(突变自检钉住)。
package protocol

import "encoding/json"

// ---- Gemini finishReason ----

// geminiFinishChatToWire canonical chat finish_reason → Gemini finishReason 主映射:
// tool_calls 以 STOP 收束(Gemini 无独立工具收束 finish 值)。
var geminiFinishChatToWire = map[string]string{
	"stop":           "STOP",
	"tool_calls":     "STOP",
	"length":         "MAX_TOKENS",
	"content_filter": "SAFETY",
}

// geminiFinishWireToChat 上表之逆。不对称保真说明:canonical chat 无 finish 子类型字段,
// RECITATION/PROHIBITED_CONTENT/BLOCKLIST/SPII 与 SAFETY 同归 content_filter——五类具体
// 拦截原因经翻译路径回传会失真为 content_filter,是 canonical 模型的固有边界(直通路径
// 逐字节保真,不受影响);不扩 canonical(契约级),只消出站入站两份手写映射。
var geminiFinishWireToChat = map[string]string{
	"STOP":               "stop",
	"MAX_TOKENS":         "length",
	"SAFETY":             "content_filter",
	"RECITATION":         "content_filter",
	"PROHIBITED_CONTENT": "content_filter",
	"BLOCKLIST":          "content_filter",
	"SPII":               "content_filter",
}

// GeminiFinishReasonFromChat chat finish_reason → Gemini finishReason,未知值兜底 STOP。
func GeminiFinishReasonFromChat(finish string) string {
	if v, ok := geminiFinishChatToWire[finish]; ok {
		return v
	}
	return "STOP"
}

// GeminiFinishReasonToChat Gemini finishReason → chat finish_reason,未知新值兜底 stop。
func GeminiFinishReasonToChat(finish string) string {
	if v, ok := geminiFinishWireToChat[finish]; ok {
		return v
	}
	return "stop"
}

// ---- Anthropic stop_reason ----

// anthropicStopFromChat canonical chat finish_reason → Anthropic stop_reason 主映射。
var anthropicStopFromChat = map[string]string{
	"stop":       "end_turn",
	"length":     "max_tokens",
	"tool_calls": "tool_use",
}

// anthropicStopToChat 上表之逆。不对称保真说明与 geminiFinishWireToChat 同理:
// stop_sequence/pause_turn 归 stop、model_context_window_exceeded 归 length、refusal 归
// content_filter——反向子类型经翻译路径回传失真为基值;content_filter 在 chat→anthropic
// 方向无承载值(返回 nil),refusal 回环不闭合,均为 canonical 固有边界。
var anthropicStopToChat = map[string]string{
	"end_turn":                      "stop",
	"stop_sequence":                 "stop",
	"pause_turn":                    "stop",
	"max_tokens":                    "length",
	"model_context_window_exceeded": "length",
	"tool_use":                      "tool_calls",
	"refusal":                       "content_filter",
}

// AnthropicStopReasonFromChat chat finish_reason → Anthropic stop_reason;
// Anthropic 无承载值的 finish(content_filter 等)返回 nil(字段缺席语义)。
func AnthropicStopReasonFromChat(finish string) any {
	if v, ok := anthropicStopFromChat[finish]; ok {
		return v
	}
	return nil
}

// AnthropicStopReasonToChat Anthropic stop_reason → chat finish_reason;空串原样返回
// (上游未给 stop_reason 时 finish_reason 保持空),未识别新值兜底 stop。
func AnthropicStopReasonToChat(stop string) string {
	if stop == "" {
		return ""
	}
	if v, ok := anthropicStopToChat[stop]; ok {
		return v
	}
	return "stop"
}

// ---- tool_choice 双向表 ----

// geminiToolModeToChat Gemini functionCallingConfig.mode → chat tool_choice 枚举;
// 单元素 allowedFunctionNames → 具名 function 形态属结构映射,不入枚举表。
var geminiToolModeToChat = map[string]string{
	"AUTO": "auto",
	"ANY":  "required",
	"NONE": "none",
}

// geminiToolModeFromChat 上表之逆。两向分表持有而非运行时反查:新增值必须两处同补,
// 反查表会把「只补一向」的漂移静默化。
var geminiToolModeFromChat = map[string]string{
	"auto":     "AUTO",
	"required": "ANY",
	"none":     "NONE",
}

// anthropicToolChoiceToChat Anthropic tool_choice type → chat 枚举;any→required 是
// 词汇差异(Anthropic 无 required 字面量)。
var anthropicToolChoiceToChat = map[string]string{
	"auto": "auto",
	"any":  "required",
	"none": "none",
}

// anthropicToolChoiceFromChat 上表之逆,分表理由同 geminiToolModeFromChat。
var anthropicToolChoiceFromChat = map[string]string{
	"auto":     "auto",
	"required": "any",
	"none":     "none",
}

// GeminiToolChoiceFromChat canonical tool_choice → Gemini functionCallingConfig 子形态
// (mode/allowedFunctionNames),出站直出 map;具名 function → ANY+单元素名单,与入站方向
// 的单元素名单→具名互为镜像。无对应语义(畸形/未知形态)返回 nil 交出站静默丢弃——
// canonical 侧 tool_choice 不经校验直传,防御性收敛避免畸形对象出站(旧实现对此类形态
// 存在类型断言 panic 路径,收敛时一并消除)。
func GeminiToolChoiceFromChat(raw json.RawMessage) map[string]any {
	var tc any
	if json.Unmarshal(raw, &tc) != nil {
		return nil
	}
	switch v := tc.(type) {
	case string:
		if mode, ok := geminiToolModeFromChat[v]; ok {
			return map[string]any{"mode": mode}
		}
	case map[string]any:
		if fn, ok := v["function"].(map[string]any); ok {
			if name, _ := fn["name"].(string); name != "" {
				return map[string]any{"mode": "ANY", "allowedFunctionNames": []string{name}}
			}
		}
	}
	return nil
}

// AnthropicToolChoiceLiteral canonical tool_choice → Anthropic tool_choice JSON 字面量。
// 字符串枚举(auto/required/none)是三入站翻译的 canonical 主要产物,经表映射;
// 对象形态(type/function.name)维持既有解析;具名 function → {type:tool,name}。
// 无对应语义(畸形/未知)返回 nil 交出站静默丢弃。
// 行为对齐注记:旧 bridge 实现只解对象形态,字符串枚举被静默丢弃(无 fixture 钉住)——
// required→any 的工具强制语义会整段丢失,本函数按双向表补齐(2026-12-27 评审修复)。
func AnthropicToolChoiceLiteral(raw json.RawMessage) json.RawMessage {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		if v, ok := anthropicToolChoiceFromChat[s]; ok {
			return json.RawMessage(`{"type":"` + v + `"}`)
		}
		return nil
	}
	var tc struct {
		Type     string `json:"type"`
		Function struct {
			Name string `json:"name"`
		} `json:"function"`
	}
	if json.Unmarshal(raw, &tc) != nil {
		return nil
	}
	if tc.Type == "function" && tc.Function.Name != "" {
		b, _ := json.Marshal(map[string]string{"type": "tool", "name": tc.Function.Name})
		return b
	}
	if v, ok := anthropicToolChoiceFromChat[tc.Type]; ok {
		return json.RawMessage(`{"type":"` + v + `"}`)
	}
	return nil
}
