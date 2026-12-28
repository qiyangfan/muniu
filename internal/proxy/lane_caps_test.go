// laneCaps 能力表的表值对照测试:每个表值与收敛前的散布 switch 分支逐点等价,
// 改表值即行为契约级(本表是 M15 收敛的唯一事实源)。
package proxy

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/solvela/muniu/internal/adapter"
	"github.com/solvela/muniu/internal/protocol"
)

func TestLaneCaps_oauth可达性对照(t *testing.T) {
	oauth := map[string]string{"sub": adapter.AuthOAuth}
	anth := &inboundNative{proto: protocol.InboundMessages}
	resp := &inboundNative{proto: protocol.InboundResponses}
	gem := &inboundNative{proto: protocol.InboundGemini}
	r := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/v1/chat/completions", nil)
	gemLane := withLane(r, protocol.InboundGemini)
	cases := []struct {
		name string
		r    *http.Request
		nat  *inboundNative
		want bool
	}{
		{"messages 入站放行", r, anth, false},
		{"responses 入站跳过", r, resp, true},
		{"gemini 入站跳过", r, gem, true},
		{"裸 chat 放行", r, nil, false},
		{"gemini lane 标记兜底跳过", gemLane, nil, true},
	}
	for _, tc := range cases {
		if got := oauthSkippedLane(tc.r, tc.nat, oauth, "sub"); got != tc.want {
			t.Fatalf("[%s] oauthSkippedLane = %v,期望 %v", tc.name, got, tc.want)
		}
	}
	// 非 oauth 渠道恒放行,与 lane 无关
	if oauthSkippedLane(r, gem, oauth, "other") {
		t.Fatal("非 oauth 渠道不得收窄")
	}
}

func TestLaneCaps_亲和参与对照(t *testing.T) {
	cases := []struct {
		name string
		nat  *inboundNative
		lane protocol.InboundProtocol
		want bool
	}{
		{"裸 chat 参与", nil, "", true},
		{"messages 参与", &inboundNative{proto: protocol.InboundMessages}, "", true},
		{"responses 排除", &inboundNative{proto: protocol.InboundResponses}, "", false},
		{"gemini 排除", &inboundNative{proto: protocol.InboundGemini}, "", false},
	}
	for _, tc := range cases {
		proto := tc.lane
		if tc.nat != nil {
			proto = tc.nat.proto
		}
		if got := laneCaps[proto].affinity; got != tc.want {
			t.Fatalf("[%s] affinity = %v,期望 %v", tc.name, got, tc.want)
		}
	}
}

func TestLaneCaps_治理评估与usage键对照(t *testing.T) {
	if !laneCaps[protocol.InboundGemini].governCanonical {
		t.Fatal("gemini 直通治理评估必须取 canonical(采样参数嵌套且命名不同)")
	}
	if laneCaps[protocol.InboundMessages].governCanonical || laneCaps[protocol.InboundResponses].governCanonical {
		t.Fatal("messages/responses 维持原始体评估,覆盖翻译器丢弃的参数")
	}
	if got := nativeUsageOf(protocol.InboundGemini, []byte(`"u"`), []byte(`"m"`)); string(got) != `"m"` {
		t.Fatal("gemini 原生 usage 键应为 usageMetadata")
	}
	if got := nativeUsageOf(protocol.InboundResponses, []byte(`"u"`), []byte(`"m"`)); string(got) != `"u"` {
		t.Fatal("responses 原生 usage 键应为 usage")
	}
	if got := nativeUsageOf(protocol.InboundMessages, []byte(`"u"`), []byte(`"m"`)); string(got) != `"u"` {
		t.Fatal("messages 原生 usage 键应为 usage")
	}
}

func TestLaneCaps_canonical转换对照(t *testing.T) {
	ad := adapter.NewOpenAI("http://127.0.0.1:1", "")
	body := []byte(`{"id":"x"}`)
	for _, proto := range []protocol.InboundProtocol{protocol.InboundMessages, protocol.InboundGemini} {
		if got := canonicalFromNative(ad, proto, body); got == nil {
			t.Fatalf("%s 直通响应应走适配器 RewriteResponse 转 canonical", proto)
		}
	}
	if got := canonicalFromNative(ad, protocol.InboundResponses, body); got == nil {
		t.Fatal("responses 直通响应应走受限逆映射转 canonical")
	}
	if got := canonicalFromNative(ad, protocol.InboundProtocol("chat"), body); got != nil {
		t.Fatal("无表项协议应返回 nil(跨协议不可命中降级)")
	}
}

func TestLaneCaps_升格信封形态对照(t *testing.T) {
	p := New(Config{Logger: laneTestLogger()})
	cases := []struct {
		name      string
		proto     protocol.InboundProtocol
		wantPart  string
		notWanted bool // true 表示断言不含 wantPart(通用信封形态)
	}{
		{"messages 升格 Anthropic 形态", protocol.InboundMessages, `"type":"error"`, false},
		{"gemini 升格 Gemini 形态", protocol.InboundGemini, `"status":"INVALID_ARGUMENT"`, false},
		{"responses 升格通用信封", protocol.InboundResponses, `"type":"bad_request"`, false},
	}
	for _, tc := range cases {
		nat := &inboundNative{proto: tc.proto, ineligCode: "content_block_unsupported",
			ineligMsg: "v1 仅支持 text/tool_use/tool_result 内容块"}
		w := httptest.NewRecorder()
		r := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/v1/x", strings.NewReader(`{}`))
		p.upgradeIneligible(w, r, nat)
		if w.Code != http.StatusBadRequest {
			t.Fatalf("[%s] 升格应 400,实际 %d", tc.name, w.Code)
		}
		if !strings.Contains(w.Body.String(), tc.wantPart) {
			t.Fatalf("[%s] 信封形态不符: %s", tc.name, w.Body.String())
		}
	}
}
