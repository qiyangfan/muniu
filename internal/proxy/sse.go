package proxy

import (
	"bytes"
	"encoding/json"
	"strings"
)

// SSE wire 层共享纯函数：三条入站翻译链（messages/responses/gemini）的 writer 六胞胎
// 曾各自复制同一段拼帧循环与错误帧探测；此处收敛为包级单源，协议差异留在各自 feedFrame。

// sseDataPrefix SSE data 帧前缀；appendSSE 与 splitSSEFrames 共用以防两端漂移。
const sseDataPrefix = "data: "

// sseAbortMsg 流中断兜底文案：错误帧缺 message 或断流补帧时统一使用，
// 与 stream.go 的 writeStreamAbort、messages/responses 的 finish 兜底同源。
const sseAbortMsg = "上游流中断,已生成部分可能不完整"

// splitSSEFrames 从 tail 缓冲中切出全部完整 SSE 帧（以 "\n\n" 分界），逐帧回调 feed；
// tail 原地截断保留残尾半帧，下次写入续拼。回调返回错误即中断并原样上抛。
// 返回值：处理是否完整走完（false = feed 报错，调用方应停止写入）。
func splitSSEFrames(tail *[]byte, feed func(line string) error) (bool, error) {
	for {
		idx := bytes.Index(*tail, []byte("\n\n"))
		if idx < 0 {
			return true, nil
		}
		line := strings.TrimPrefix(string((*tail)[:idx]), sseDataPrefix)
		*tail = (*tail)[idx+2:]
		if err := feed(strings.TrimSpace(line)); err != nil {
			return false, err
		}
	}
}

// sseErrorProbe 流中错误帧探测：OpenAI 形态 {"error":{"message":...[, "type":...]}}。
// messages/responses 只取 message；gemini 还需 type 映射状态码，故两档探测。
type sseErrorProbe struct {
	Error *struct {
		Message string `json:"message"`
		Type    string `json:"type"`
	} `json:"error"`
}

// probeSSEError 解析一帧 data 是否为错误信封；命中返回 message（缺省回退中断文案）与 type。
// JSON 解析失败或无 error 字段返回 ok=false，调用方按正常内容帧处理。
func probeSSEError(line string) (msg, errType string, ok bool) {
	var probe sseErrorProbe
	if json.Unmarshal([]byte(line), &probe) != nil || probe.Error == nil {
		return "", "", false
	}
	msg = probe.Error.Message
	if msg == "" {
		msg = sseAbortMsg
	}
	return msg, probe.Error.Type, true
}
