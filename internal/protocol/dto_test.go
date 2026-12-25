package protocol

import (
	"encoding/json"
	"testing"
)

// TestCacheReadKeys_去重与非空 方言键表自身约束:键唯一且非空,防止单源表被随
// 手编辑出重复/空键(重复键只会拖慢判定,空键会匹配任何 map 的空串键)。
func TestCacheReadKeys_去重与非空(t *testing.T) {
	seen := map[string]bool{}
	for _, k := range CacheReadKeys {
		if k == "" {
			t.Fatalf("CacheReadKeys 含空键")
		}
		if seen[k] {
			t.Fatalf("CacheReadKeys 重复键 %q", k)
		}
		seen[k] = true
	}
	if len(CacheReadKeys) < 3 {
		t.Fatalf("CacheReadKeys 至少覆盖 openai/deepseek/anthropic 三族,当前 %d 项", len(CacheReadKeys))
	}
}

// TestCacheReadKeys_三方言键在表内 对拍:读侧判定(proxy/cache_affinity extractCacheRead)
// 与写侧归一(adapter openai 平铺回落/deepseek quirk/anthropic 桥接)共享此表,
// 任一方言键缺失会导致缓存读证据判定漏掉该族上游,这里把三族代表键钉死。
func TestCacheReadKeys_三方言键在表内(t *testing.T) {
	required := []string{
		"cached_tokens",           // openai/moonshot 顶层与 details 嵌套
		"prompt_cache_hit_tokens", // deepseek quirk 写侧顶层键
		"cache_read_input_tokens", // anthropic 桥接归一键
	}
	seen := map[string]bool{}
	for _, k := range CacheReadKeys {
		seen[k] = true
	}
	for _, k := range required {
		if !seen[k] {
			t.Fatalf("CacheReadKeys 缺少方言键 %q(读侧判定将漏掉该族上游)", k)
		}
	}
}

// TestIsSSEHeartbeat 心跳判定边界:空 data/纯空白/注释帧命中,数据帧与 [DONE] 不命中。
func TestIsSSEHeartbeat(t *testing.T) {
	cases := []struct {
		data string
		want bool
	}{
		{"", true},
		{"   \n", true},
		{": ping", true},
		{":keepalive\n\n", true},
		{`{"choices":[]}`, false},
		{"[DONE]", false},
	}
	for _, tc := range cases {
		if got := IsSSEHeartbeat([]byte(tc.data)); got != tc.want {
			t.Errorf("IsSSEHeartbeat(%q) = %v, want %v", tc.data, got, tc.want)
		}
	}
}

// TestNewChatToolCall wire 形态回归:type 恒 function,字段逐位落位。
func TestNewChatToolCall(t *testing.T) {
	tc := NewChatToolCall(2, "call_x", "get_weather", `{"city":"hangzhou"}`)
	if tc.Index != 2 || tc.ID != "call_x" || tc.Type != "function" {
		t.Fatalf("标量字段漂移: %+v", tc)
	}
	if tc.Function.Name != "get_weather" || tc.Function.Arguments != `{"city":"hangzhou"}` {
		t.Fatalf("function 字段漂移: %+v", tc)
	}
	b, err := json.Marshal(tc)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	want := `{"index":2,"id":"call_x","type":"function","function":{"name":"get_weather","arguments":"{\"city\":\"hangzhou\"}"}}`
	if string(b) != want {
		t.Fatalf("wire 形态漂移:\n got %s\nwant %s", b, want)
	}
}

// TestToolCallDelta_解析 gemini 侧无 id 字段不报错,index 指针保缺省语义。
func TestToolCallDelta_解析(t *testing.T) {
	var withID ToolCallDelta
	if err := json.Unmarshal([]byte(`{"index":1,"id":"call_a","function":{"name":"f","arguments":"{}"}}`), &withID); err != nil {
		t.Fatalf("带 id 解析: %v", err)
	}
	if withID.ID != "call_a" || withID.Index == nil || *withID.Index != 1 {
		t.Fatalf("带 id 字段漂移: %+v", withID)
	}
	var noID ToolCallDelta
	if err := json.Unmarshal([]byte(`{"index":3,"function":{"name":"g","arguments":"x"}}`), &noID); err != nil {
		t.Fatalf("无 id 解析: %v", err)
	}
	if noID.ID != "" || noID.Index == nil || *noID.Index != 3 {
		t.Fatalf("无 id 字段漂移: %+v", noID)
	}
}
