// M6 入站翻译骨架单源:三入站协议(responses/messages/gemini)手写 canonical JSON 组装、
// 「字符串快捷形态」探测与消息部件累积器曾三写平行实现,收敛于此;字段序即 wire 契约,
// 协议差异以参数表达,不再三处漂移。
package protocol

import (
	"encoding/json"
	"fmt"
	"strings"
)

// canonicalBuilder canonical chat 请求的 JSON 组装单源:骨架固定为
// 「model + messages + 采样/流式 + tools + tool_choice」,三协议字段集合与顺序差异
// 经 samplingFields/writeRawField 参数表达。
type canonicalBuilder struct {
	b strings.Builder
}

// open 写出 model 字段,请求体以此为首个键。
func (cb *canonicalBuilder) open(model string) {
	cb.b.WriteString(`{"model":`)
	cb.b.Write(mustJSON(model))
}

// writeMessages 追加 messages 数组,元素为各协议翻译产出的 JSON 字面量。
func (cb *canonicalBuilder) writeMessages(msgs []string) {
	cb.b.WriteString(`,"messages":[` + strings.Join(msgs, ",") + `]`)
}

// samplingFields 采样参数集合,零值字段不写出。maxTokensFirst 显式表达 responses/anthropic
// 与 gemini 的字段序差异(max_tokens 在温度对之前/之后)——字段序即 wire 契约,不得隐式统一。
// topK 为 canonical 的 qwen 系承载键(gemini topK 直入),与 top_p 同缝透传,治理 Raw 层可裁决。
type samplingFields struct {
	stream         bool
	maxTokens      *int64
	temperature    *float64
	topP           *float64
	topK           *float64
	stop           []string
	maxTokensFirst bool
}

// writeSampling 追加 stream 与采样参数;max_tokens 须 >0 才写出——三协议对齐的防御
// (responses 曾缺该守卫,0 值会直传上游),收敛后在单点生效。
func (cb *canonicalBuilder) writeSampling(f samplingFields) {
	if f.stream {
		cb.b.WriteString(`,"stream":true`)
	}
	if f.maxTokensFirst {
		cb.writeMaxTokens(f.maxTokens)
	}
	if f.temperature != nil {
		cb.b.WriteString(`,"temperature":` + fmt.Sprint(*f.temperature))
	}
	if f.topP != nil {
		cb.b.WriteString(`,"top_p":` + fmt.Sprint(*f.topP))
	}
	if f.topK != nil {
		cb.b.WriteString(`,"top_k":` + fmt.Sprint(*f.topK))
	}
	if !f.maxTokensFirst {
		cb.writeMaxTokens(f.maxTokens)
	}
	if len(f.stop) > 0 {
		tj, _ := json.Marshal(f.stop)
		cb.b.WriteString(`,"stop":` + string(tj))
	}
}

// writeMaxTokens 0/负值不进 canonical 直传上游。
func (cb *canonicalBuilder) writeMaxTokens(v *int64) {
	if v != nil && *v > 0 {
		cb.b.WriteString(`,"max_tokens":` + fmt.Sprint(*v))
	}
}

// writeRawField 追加非空 JSON 字面量字段(tools/tool_choice 共用;空串表示缺省不写)。
func (cb *canonicalBuilder) writeRawField(name, literal string) {
	if literal != "" {
		cb.b.WriteString(`,"` + name + `":` + literal)
	}
}

// finish 收尾闭合对象并返回 canonical 字节,交既有解析器回填 typed 字段。
func (cb *canonicalBuilder) finish() []byte {
	cb.b.WriteString(`}`)
	return []byte(cb.b.String())
}

// rawIsJSONString 顶层字符串快捷形态探测:三协议的「字符串或块数组」两形态探测曾六处
// 手写 raw[0]=='"' 拼积木,收敛单源;len==0 或非字符串返回 false。
func rawIsJSONString(raw json.RawMessage) bool {
	return len(raw) > 0 && raw[0] == '"'
}

// rawJSONString 顶层字符串形态解码。探测与解码分立:部分调用方需保留原始字节
// (content 原样入 canonical,解码重编码会改写转义形态);解码失败返回 false,
// 调用方落入块数组分支后以各自的非法码拒绝,错误归类与拆分前一致。
func rawJSONString(raw json.RawMessage) (string, bool) {
	if !rawIsJSONString(raw) {
		return "", false
	}
	var s string
	if json.Unmarshal(raw, &s) != nil {
		return "", false
	}
	return s, true
}

// toolDecl tools→chat 收敛的单个声明中间形态:协议差异(源 DTO 字段、parameters 存在
// 语义、错误归类)已在调用方展开,此处只做 chat function 数组的统一编码。
type toolDecl struct {
	Name        string
	Description string
	Parameters  json.RawMessage // 原样保留协议 schema,避免大整数经 float64 舍入
	HasParams   bool
}

// chatToolsJSON toolDecl 列表 → chat tools 数组字面量,空列表返回空串(字段缺省)。
// 键序由 json.Marshal 的 map 键排序决定,组装顺序不影响 wire 字节。
func chatToolsJSON(decls []toolDecl) string {
	if len(decls) == 0 {
		return ""
	}
	out := make([]map[string]any, 0, len(decls))
	for _, d := range decls {
		fn := map[string]any{"name": d.Name}
		if d.Description != "" {
			fn["description"] = d.Description
		}
		if d.HasParams {
			fn["parameters"] = d.Parameters
		}
		out = append(out, map[string]any{"type": "function", "function": fn})
	}
	tj, _ := json.Marshal(out)
	return string(tj)
}

// partAcc 入站部件累积共享基座:anthropic msgBlocksAcc 与 gemini geminiPartsAcc 的
// 「文本等待换行合并、工具调用成组、收束并入 tool_calls 消息」语义逐字节同构,收拢于此;
// 协议差异(多模态图片、块类型分派)留具体累积器扩展。
type partAcc struct {
	role      string
	msgs      []string
	textParts []string
	toolCalls []string
}

// addText 累积文本部件,等待 flush 换行合并(多部件合并规则三协议同规)。
func (a *partAcc) addText(s string) {
	a.textParts = append(a.textParts, s)
}

// flushPlainText 纯文本基线 flush:多部件换行合并为同角色单条消息;多模态子类型
// (geminiPartsAcc)覆写同签名方法扩展 image_url 形态。
func (a *partAcc) flushPlainText() {
	if len(a.textParts) == 0 {
		return
	}
	a.msgs = append(a.msgs, chatUserTextJSON(a.role, strings.Join(a.textParts, "\n")))
	a.textParts = nil
}

// accDone 收束单源:有工具调用时文本并入 tool_calls 消息(content 为 null 或合并文本),
// 否则交 flush 补发纯文本消息。flush 以参数显式传入——Go 嵌入无虚分派,基座内的方法
// 调用不会路由到子类型覆写,必须由具体累积器把自己(或覆写)的 flush 递进来。
func accDone(a *partAcc, flush func()) []string {
	if len(a.toolCalls) > 0 {
		content := "null"
		if len(a.textParts) > 0 {
			content = string(mustJSON(strings.Join(a.textParts, "\n")))
		}
		a.msgs = append(a.msgs, `{"role":`+string(mustJSON(a.role))+`,"content":`+content+
			`,"tool_calls":[`+strings.Join(a.toolCalls, ",")+`]}`)
		return a.msgs
	}
	flush()
	return a.msgs
}
