package protocol

import (
	"encoding/json"
	"strings"
)

// 本文件承载「跨包复用的 wire 形态单源」:canonical 消息信封、chat tool_call、
// OpenAI function tool、tool_call 增量解析形态与 SSE 心跳判定。这些结构曾在
// adapter/gemini.go、adapter/bridge/anthropic.go、protocol/responses.go 各持一份
// 逐字段相同的副本(注释互指保持一致,无编译期联动),协议语义属于 protocol 单源
// 职责,且三方所在包均已 import protocol,复制理由不成立。

// ChatToolCall 是 chat 响应内 tool_calls 元素的固定形态(非流式完整对象)。
type ChatToolCall struct {
	Index    int    `json:"index"`
	ID       string `json:"id"`
	Type     string `json:"type"`
	Function struct {
		Name      string `json:"name"`
		Arguments string `json:"arguments"`
	} `json:"function"`
}

// NewChatToolCall 构造 type=function 的完整工具调用对象。
func NewChatToolCall(index int, id, name, arguments string) ChatToolCall {
	tc := ChatToolCall{Index: index, ID: id, Type: "function"}
	tc.Function.Name = name
	tc.Function.Arguments = arguments
	return tc
}

// EnvMessage 是 canonical Raw 信封中的单条消息:Message 结构不携带
// tool_calls/tool_call_id,桥接类适配器从 Raw 层解出此形态。
type EnvMessage struct {
	Role       string          `json:"role"`
	Content    json.RawMessage `json:"content"`
	ToolCalls  []EnvToolCall   `json:"tool_calls"`
	ToolCallID string          `json:"tool_call_id"`
}

// EnvToolCall 是 assistant 消息内单个工具调用的形态。
type EnvToolCall struct {
	ID       string `json:"id"`
	Function struct {
		Name      string `json:"name"`
		Arguments string `json:"arguments"`
	} `json:"function"`
}

// FunctionTool 是 canonical tools 数组的元素形态(OpenAI function tool wire)。
type FunctionTool struct {
	Type     string `json:"type"`
	Function struct {
		Name        string          `json:"name"`
		Description string          `json:"description"`
		Parameters  json.RawMessage `json:"parameters"`
	} `json:"function"`
}

// ToolCallDelta 是 chat 流帧 tool_calls 增量的解析形态(按内层 index 累积);
// gemini 侧无 id 字段,零值不影响累积。
type ToolCallDelta struct {
	Index    *int   `json:"index"`
	ID       string `json:"id"`
	Function struct {
		Name      string `json:"name"`
		Arguments string `json:"arguments"`
	} `json:"function"`
}

// CacheReadKeys 缓存读方言键单源:proxy/cache_affinity 的缓存读证据判定消费此表
// (usage 对象两层探测,键序即判定优先序)。写侧归一是结构化字段(openai 平铺回落、
// deepseek quirk 顶层键、anthropic 桥接归一),不经本表;新增方言键时表与写侧须同步补。
var CacheReadKeys = []string{
	"cached_tokens",           // openai/moonshot 顶层与 details 嵌套
	"prompt_cache_hit_tokens", // deepseek
	"cache_read_input_tokens", // anthropic
}

// IsSSEHeartbeat 空 data 或纯注释(冒号开头)事件判定:SSE 心跳对客户端不可见也
// 不报错,按解析失败处理会把合法心跳误判为上游断流,长流在心跳点被随机切断。
func IsSSEHeartbeat(data []byte) bool {
	trimmed := strings.TrimSpace(string(data))
	return trimmed == "" || strings.HasPrefix(trimmed, ":")
}
