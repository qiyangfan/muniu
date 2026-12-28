// 枚举化改造的对拍护栏:对外记录面(落账行 status 串、指标标签、跳因信封文案)逐字节
// 与历史字面量一致;改串值即契约级,本文件是改串值的门。
package proxy

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/solvela/muniu/internal/protocol"
)

// TestMeterStatus_记录面串值对拍 落账行 status 列与指标 status 标签的三态串值,
// 与历史字面量 "ok"/"error"/"client_cancel" 逐字节一致。
func TestMeterStatus_记录面串值对拍(t *testing.T) {
	cases := []struct {
		s    meterStatus
		want string
	}{
		{statusOK, "ok"},
		{statusError, "error"},
		{statusClientCancel, "client_cancel"},
	}
	for _, tc := range cases {
		if got := tc.s.String(); got != tc.want {
			t.Fatalf("meterStatus(%d).String() = %q,与历史字面量 %q 不一致", tc.s, got, tc.want)
		}
	}
	if got := (meterState{}).status.String(); got != "ok" {
		t.Fatalf("零值 status 串值应为 ok(落账面缺省形态),实际 %q", got)
	}
}

// TestAffinityResult_指标串值对拍 亲和查表三态的指标/日志串值与历史字面量一致。
func TestAffinityResult_指标串值对拍(t *testing.T) {
	cases := []struct {
		r    affinityResult
		want string
	}{
		{affinityHit, "hit"},
		{affinityStale, "stale"},
		{affinityMiss, "miss"},
	}
	for _, tc := range cases {
		if got := tc.r.String(); got != tc.want {
			t.Fatalf("affinityResult(%d).String() = %q,与历史字面量 %q 不一致", tc.r, got, tc.want)
		}
	}
	if got := affinityResult(99).String(); got != "miss" {
		t.Fatalf("未知值应按 miss 兜底(查表失败缺省形态),实际 %q", got)
	}
}

// TestSkipEnvelope_唯一跳因信封文案对拍 耗尽出口的具名信封 typ/code/msg 与收敛前
// 三连 if 分支逐字节一致(oauth 文案含 lane 语境插值两形态)。
func TestSkipEnvelope_唯一跳因信封文案对拍(t *testing.T) {
	cases := []struct {
		kind    skipKind
		typ     string
		code    string
		scope   string
		wantMsg string
	}{
		{skipBridge, protocol.TypeBadRequest, bridgeToolUnsupportedCode, chatLaneScope,
			"Anthropic 桥接暂不支持工具多轮对话(role=tool / tool_calls),请改用原生兼容上游或去除工具上下文"},
		{skipCircuit, protocol.TypeUnavailable, providerCircuitOpenCode, chatLaneScope,
			"上游渠道处于健康熔断期,请稍后重试;可为该别名配置多候选实现透明降级"},
		{skipOAuth, protocol.TypeBadRequest, oauthLaneUnsupportedCode, chatLaneScope,
			"该别名的候选均为 OAuth 订阅渠道,不支持当前入站 lane(仅 chat/messages 可达),请为别名配置非 oauth 候选"},
		{skipOAuth, protocol.TypeBadRequest, oauthLaneUnsupportedCode, " embeddings lane",
			"该别名的候选均为 OAuth 订阅渠道,不支持 embeddings lane,请为别名配置非 oauth 候选"},
		{skipOAuth, protocol.TypeBadRequest, oauthLaneUnsupportedCode, " 多模态 embeddings lane",
			"该别名的候选均为 OAuth 订阅渠道,不支持 多模态 embeddings lane,请为别名配置非 oauth 候选"},
	}
	for _, tc := range cases {
		e, ok := skipEnvelopes[tc.kind]
		if !ok {
			t.Fatalf("跳因 %d 应有具名信封", tc.kind)
		}
		if e.typ != tc.typ || e.code != tc.code {
			t.Fatalf("[%s] typ/code 不符: %s/%s", tc.code, e.typ, e.code)
		}
		if got := skipEnvelopeMsg(e, tc.scope); got != tc.wantMsg {
			t.Fatalf("[%s] 信封文案不符:\n got=%q\nwant=%q", tc.code, got, tc.wantMsg)
		}
	}
	if _, ok := skipEnvelopes[skipOther]; ok {
		t.Fatal("skipOther 不应有具名信封(池耗尽分级由 writePoolExhausted 承载)")
	}
}

// TestSSE_兜底文案与终态帧对拍 两具名兜底与 [DONE] 终态帧的串值。
func TestSSE_兜底文案与终态帧对拍(t *testing.T) {
	if sseAbortMsg != "上游流中断,已生成部分可能不完整" {
		t.Fatalf("流中断兜底文案漂移: %q", sseAbortMsg)
	}
	if pipelineFailedMsg != "上游处理失败" {
		t.Fatalf("管道失败兜底文案漂移: %q", pipelineFailedMsg)
	}
	if sseDoneFrame != "data: [DONE]\n\n" {
		t.Fatalf("[DONE] 终态帧漂移: %q", sseDoneFrame)
	}
	// 流中错误帧兜底用中断文案,残留改写兜底用管道失败文案,两域不得混用
	msg, _, ok := probeSSEError(`{"error":{"type":"upstream_error"}}`)
	if !ok || msg != sseAbortMsg {
		t.Fatalf("流中错误帧空 message 应回退中断文案: %q", msg)
	}
	msg, _, ok = probeSSEErrorFallback(`{"error":{"type":"upstream_error"}}`, pipelineFailedMsg)
	if !ok || msg != pipelineFailedMsg {
		t.Fatalf("残留改写空 message 应回退管道失败文案: %q", msg)
	}
}

// TestValidUsageRaw_判定语义表驱动 非空非 null 即有效,与历史内联比较逐点等价。
func TestValidUsageRaw_判定语义表驱动(t *testing.T) {
	cases := []struct {
		raw  string
		want bool
	}{
		{`{"prompt_tokens":1}`, true},
		{`{}`, true},
		{`null`, false},
		{``, false},
		{`[]`, true},
	}
	for _, tc := range cases {
		if got := validUsageRaw([]byte(tc.raw)); got != tc.want {
			t.Fatalf("validUsageRaw(%q) = %v,期望 %v", tc.raw, got, tc.want)
		}
	}
}

// TestWriteUpstreamResponse_回放单点形态 全头档/仅 CT 档/兜底形态的回放字节与状态。
func TestWriteUpstreamResponse_回放单点形态(t *testing.T) {
	t.Run("全头档剥离逐跳头", func(t *testing.T) {
		h := http.Header{}
		h.Set("Content-Type", "application/json")
		h.Set("X-Request-Id", "r1")
		h.Set("Connection", "close")
		w := httptest.NewRecorder()
		writeUpstreamResponse(w, 502, h, "", []byte(`{"error":{}}`))
		if w.Code != 502 || w.Body.String() != `{"error":{}}` {
			t.Fatalf("回放状态/体不符: %d %s", w.Code, w.Body.String())
		}
		if w.Header().Get("X-Request-Id") != "r1" || w.Header().Get("Connection") != "" {
			t.Fatalf("全头透传/逐跳剥离不符: %v", w.Header())
		}
	})
	t.Run("仅CT档空值兜底", func(t *testing.T) {
		w := httptest.NewRecorder()
		writeUpstreamResponse(w, 503, nil, "", []byte("upstream"))
		if got := w.Header().Get("Content-Type"); got != "application/json" {
			t.Fatalf("CT 空值应兜底 application/json,实际 %q", got)
		}
		if w.Code != 503 {
			t.Fatalf("状态透传不符: %d", w.Code)
		}
	})
	t.Run("仅CT档携带上游CT", func(t *testing.T) {
		w := httptest.NewRecorder()
		writeUpstreamResponse(w, 0, nil, "text/plain", []byte("x"))
		if got := w.Header().Get("Content-Type"); got != "text/plain" {
			t.Fatalf("CT 透传不符: %q", got)
		}
		if w.Code != http.StatusBadGateway {
			t.Fatalf("状态零值应兜底 502,实际 %d", w.Code)
		}
	})
}
