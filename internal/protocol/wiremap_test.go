// M5 双向映射单源的映射级回环单测:出站∘入站=恒等(canonical 可承载的值逐个断言),
// 不可承载值断言已知失真点并注释。表值改动会在此显红(突变自检钉住)。
// gemini 请求级回环另见 gemini_test.go 的语料回环对拍。
package protocol

import (
	"encoding/json"
	"testing"
)

// TestGeminiFinish_双向映射回环 chat→wire→chat 恒等,子类型失真点显式断言。
func TestGeminiFinish_双向映射回环(t *testing.T) {
	for _, c := range []struct{ chat, wire, back string }{
		{"stop", "STOP", "stop"},
		{"length", "MAX_TOKENS", "length"},
		{"content_filter", "SAFETY", "content_filter"},
		// 已知失真:canonical 无 finish 子类型,tool_calls 出站以 STOP 收束、回传退化为 stop;
		// 直通路径逐字节保真,不受影响。
		{"tool_calls", "STOP", "stop"},
	} {
		if got := GeminiFinishReasonFromChat(c.chat); got != c.wire {
			t.Fatalf("chat→wire %q: got %q want %q", c.chat, got, c.wire)
		}
		if got := GeminiFinishReasonToChat(c.wire); got != c.back {
			t.Fatalf("wire→chat %q: got %q want %q", c.wire, got, c.back)
		}
	}
	// 拦截子类型族:wire→chat 五值归 content_filter;chat→wire 无子类型承载,回环止于 content_filter
	for _, wire := range []string{"SAFETY", "RECITATION", "PROHIBITED_CONTENT", "BLOCKLIST", "SPII"} {
		if got := GeminiFinishReasonToChat(wire); got != "content_filter" {
			t.Fatalf("%s 应归 content_filter: %q", wire, got)
		}
	}
	// 未知值兜底与空串
	if GeminiFinishReasonFromChat("bogus") != "STOP" || GeminiFinishReasonToChat("") != "stop" {
		t.Fatal("未知值兜底不符")
	}
}

// TestAnthropicStop_双向映射回环 chat→stop_reason→chat 恒等,子类型失真点显式断言。
func TestAnthropicStop_双向映射回环(t *testing.T) {
	for _, c := range []struct{ chat, stop, back string }{
		{"stop", "end_turn", "stop"},
		{"length", "max_tokens", "length"},
		{"tool_calls", "tool_use", "tool_calls"},
	} {
		if got := AnthropicStopReasonFromChat(c.chat); got != c.stop {
			t.Fatalf("chat→stop_reason %q: got %v want %q", c.chat, got, c.stop)
		}
		if back := AnthropicStopReasonToChat(c.stop); back != c.back {
			t.Fatalf("stop_reason→chat %q: got %q want %q", c.stop, back, c.back)
		}
	}
	// 已知失真:content_filter 在 Anthropic 无承载值 → stop_reason 为 nil;
	// 反方向 refusal 归 content_filter,回环不闭合。
	if got := AnthropicStopReasonFromChat("content_filter"); got != nil {
		t.Fatalf("content_filter 应为 nil: %v", got)
	}
	if back := AnthropicStopReasonToChat("refusal"); back != "content_filter" {
		t.Fatalf("refusal 应归 content_filter: %q", back)
	}
	// 子类型归基:end_turn 家族归 stop、context window 归 length
	for stop, want := range map[string]string{
		"stop_sequence":                 "stop",
		"pause_turn":                    "stop",
		"model_context_window_exceeded": "length",
	} {
		if back := AnthropicStopReasonToChat(stop); back != want {
			t.Fatalf("%s 应归 %s: %q", stop, want, back)
		}
	}
	if AnthropicStopReasonToChat("") != "" {
		t.Fatal("空 stop_reason 应原样返回空串")
	}
	if AnthropicStopReasonToChat("refusal_x") != "stop" {
		t.Fatal("未识别新值应兜底 stop")
	}
}

// TestGeminiToolChoice_双向映射回环 chat↔gemini toolConfig 枚举与具名形态恒等。
func TestGeminiToolChoice_双向映射回环(t *testing.T) {
	for chatLit, mode := range map[string]string{
		`"auto"`:     "AUTO",
		`"required"`: "ANY",
		`"none"`:     "NONE",
	} {
		got := GeminiToolChoiceFromChat(json.RawMessage(chatLit))
		if got == nil || got["mode"] != mode {
			t.Fatalf("chat→mode %s: got %v want %s", chatLit, got, mode)
		}
	}
	// 具名形态镜像:chat 具名 → ANY+单元素名单 → 入站回译具名
	named := GeminiToolChoiceFromChat(json.RawMessage(`{"type":"function","function":{"name":"f"}}`))
	if named == nil || named["mode"] != "ANY" {
		t.Fatalf("具名应映射 ANY+名单: %v", named)
	}
	names, ok := named["allowedFunctionNames"].([]string)
	if !ok || len(names) != 1 || names[0] != "f" {
		t.Fatalf("名单不符: %v", named)
	}
	chatBack, err := translateGeminiToolConfig(json.RawMessage(`{"functionCallingConfig":{"mode":"ANY","allowedFunctionNames":["f"]}}`))
	if err != nil || chatBack != `{"type":"function","function":{"name":"f"}}` {
		t.Fatalf("单元素名单应回译具名: %q %v", chatBack, err)
	}
	for mode, want := range map[string]string{"AUTO": `"auto"`, "NONE": `"none"`, "ANY": `"required"`} {
		lit, err := translateGeminiToolConfig(json.RawMessage(`{"functionCallingConfig":{"mode":"` + mode + `"}}`))
		if err != nil || lit != want {
			t.Fatalf("mode=%s 回译不符: %q %v", mode, lit, err)
		}
	}
	// 未声明 mode:不映射,保持上游缺省行为
	if lit, err := translateGeminiToolConfig(json.RawMessage(`{"functionCallingConfig":{}}`)); lit != "" || err != nil {
		t.Fatalf("无 mode 应返回空串: %q %v", lit, err)
	}
	// 畸形/未知形态防御:静默 nil(旧实现的类型断言 panic 路径一并消除)
	for _, bad := range []string{
		`{}`, `{"type":"auto"}`, `{"type":"function"}`, `3`,
		`{"type":"function","function":{"name":42}}`,
	} {
		if got := GeminiToolChoiceFromChat(json.RawMessage(bad)); got != nil {
			t.Fatalf("畸形 %s 应 nil: %v", bad, got)
		}
	}
}

// TestAnthropicToolChoice_双向映射回环 chat↔anthropic 枚举与具名形态恒等。
func TestAnthropicToolChoice_双向映射回环(t *testing.T) {
	for chatLit, wire := range map[string]string{
		`"auto"`:     `{"type":"auto"}`,
		`"required"`: `{"type":"any"}`,
		`"none"`:     `{"type":"none"}`,
	} {
		if got := AnthropicToolChoiceLiteral(json.RawMessage(chatLit)); string(got) != wire {
			t.Fatalf("chat→anthropic %s: got %s want %s", chatLit, got, wire)
		}
	}
	// 具名形态镜像(map 键序由 json.Marshal 排序:name 在前)
	named := AnthropicToolChoiceLiteral(json.RawMessage(`{"type":"function","function":{"name":"f"}}`))
	if string(named) != `{"name":"f","type":"tool"}` {
		t.Fatalf("具名应映射 tool: %s", named)
	}
	chatBack, err := translateToolChoice(json.RawMessage(`{"type":"tool","name":"f"}`))
	if err != nil || chatBack != `{"type":"function","function":{"name":"f"}}` {
		t.Fatalf("tool+name 应回译具名: %q %v", chatBack, err)
	}
	for typ, want := range map[string]string{"auto": `"auto"`, "any": `"required"`, "none": `"none"`} {
		lit, err := translateToolChoice(json.RawMessage(`{"type":"` + typ + `"}`))
		if err != nil || lit != want {
			t.Fatalf("type=%s 回译不符: %q %v", typ, lit, err)
		}
	}
	// 未知/畸形:出站 nil 静默丢弃、入站显式拒绝
	if got := AnthropicToolChoiceLiteral(json.RawMessage(`{"type":"bogus"}`)); got != nil {
		t.Fatalf("未知 type 应 nil: %s", got)
	}
	if _, err := translateToolChoice(json.RawMessage(`{"type":"bogus"}`)); err == nil {
		t.Fatal("未知 type 入站应拒绝")
	}
}

// TestResponsesUsage_映射回环 canonical usage → responses usage → canonical usage 恒等;
// VisionTokens 无 Responses 承载,断言已知失真点。
func TestResponsesUsage_映射回环(t *testing.T) {
	u := Usage{PromptTokens: 11, CompletionTokens: 7, CachedTokens: 3, ReasoningTokens: 2}
	ru := responsesUsageFrom(&u)
	back := chatUsageFromResponses(&ru)
	if back.PromptTokens != 11 || back.CompletionTokens != 7 || back.CachedTokens != 3 || back.ReasoningTokens != 2 {
		t.Fatalf("usage 回环失真: %+v", back)
	}
	if back.VisionTokens != 0 {
		t.Fatalf("vision_tokens 无 responses 承载,回环后必为零(已知失真点): %+v", back)
	}
	// details 键非零才带;nil usage 零值(流式 completed 的无上游 usage 形态)
	zero := responsesUsageFrom(nil)
	if zero.InputTokensDetails != nil || zero.OutputTokensDetails != nil || zero.TotalTokens != 0 {
		t.Fatalf("nil usage 应为零值形态: %+v", zero)
	}
	plain := responsesUsageFrom(&Usage{PromptTokens: 1, CompletionTokens: 2})
	if plain.InputTokensDetails != nil || plain.OutputTokensDetails != nil {
		t.Fatalf("无缓存/推理时 details 键不得出现: %+v", plain)
	}
}
