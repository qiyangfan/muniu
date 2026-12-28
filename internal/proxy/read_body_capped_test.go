// readBodyCapped 限长判别与截断处置的护栏:恰达上限属完整体,超限一字节即截断;
// 翻译/native 两条非流式路径的截断负向测试(M15 修复:截断不得静默回 2xx 半包)。
package proxy

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/solvela/muniu/internal/adapter"
	"github.com/solvela/muniu/internal/adapter/bridge"
	"github.com/solvela/muniu/internal/config"
	"github.com/solvela/muniu/internal/keypool"
)

func TestReadBodyCapped_恰达上限判完整(t *testing.T) {
	cases := []struct {
		name          string
		limit         int64
		body          string
		wantTruncated bool
	}{
		{"短于上限", 16, "0123456789", false},
		{"恰达上限属完整", 16, strings.Repeat("a", 16), false},
		{"超限一字节即截断", 16, strings.Repeat("a", 17), true},
		{"空体", 16, "", false},
	}
	for _, tc := range cases {
		b, err, truncated := readBodyCapped(strings.NewReader(tc.body), tc.limit)
		if err != nil {
			t.Fatalf("[%s] 读取不应失败: %v", tc.name, err)
		}
		if truncated != tc.wantTruncated {
			t.Fatalf("[%s] truncated = %v,期望 %v(恰达上限必须判完整,超限判截断)", tc.name, truncated, tc.wantTruncated)
		}
		if len(b) != len(tc.body) && !tc.wantTruncated {
			t.Fatalf("[%s] 完整体长度不符: %d", tc.name, len(b))
		}
	}
}

// TestNonStream_响应体超限截断不静默成功 翻译路径(readAndRewrite):上游 2xx 体超过
// 64MB 上限一字节 → 判截断交候选循环,客户端收到耗尽信封而非截断半包的 200。
func TestNonStream_响应体超限截断不静默成功(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(make([]byte, maxNonStreamBody+1)) // 恰超限一字节
	}))
	t.Cleanup(up.Close)
	reg := adapter.NewRegistry()
	reg.Register("fake", adapter.NewOpenAI(up.URL, "sk-fake"))
	p := New(Config{
		Registry: reg,
		Routes: map[string][]config.Candidate{
			"alias-a": {{Provider: "fake", Model: "up-a", Priority: 0}},
		},
		Timeouts: defTimeouts(),
		Pools: map[string]*keypool.Pool{
			"fake": keypool.NewPool([]keypool.KeyInput{{ID: "K", Value: "sk-test", Weight: 1}}),
		},
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	ts := httptest.NewServer(p.Handler())
	t.Cleanup(ts.Close)
	res, body := postChat(t, ts.URL, `{"model":"alias-a","messages":[{"role":"user","content":"hi"}]}`)
	if res.StatusCode == http.StatusOK {
		t.Fatalf("截断体不得按 200 成功交付,实际 200: %.80s", body)
	}
	if !strings.Contains(body, "all_candidates_failed") {
		t.Fatalf("截断应交候选循环耗尽出信封: %d %.120s", res.StatusCode, body)
	}
}

// TestNativeNonStream_响应体超限截断不静默成功 直通路径:messages 入站 × anthropic 候选,
// 上游 2xx 体超限一字节 → 判截断交候选循环(与翻译路径同判定),不得静默回截断 2xx 体。
// 修复前 native 读侧无 +1 判别,恰超限响应被当作完整体原样透传。
func TestNativeNonStream_响应体超限截断不静默成功(t *testing.T) {
	// 直通保真自证:入站原始体出站只做 model 原位手术,content 仍为字符串快捷形态,
	// 翻译路径会把 content 展开为部件数组——以此断言本用例确走 native 读侧。
	var anthWire atomic.Pointer[string]
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		anthWire.Store(&[]string{string(b)}[0])
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(make([]byte, maxNonStreamBody+1))
	}))
	t.Cleanup(up.Close)
	dead := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
	}))
	t.Cleanup(dead.Close)
	// anth 必须是 anthropic 原生适配器(messages 入站 × 同构直通),否则走翻译路径测不到 native 读侧。
	reg := adapter.NewRegistry()
	reg.Register("anth", bridge.NewAnthropic(up.URL, adapter.Options{}))
	reg.Register("oai", adapter.NewOpenAI(dead.URL, "sk-fake"))
	p := New(Config{
		Registry: reg,
		Providers: []config.Provider{
			{Name: "anth", Adapter: "anthropic"},
			{Name: "oai", Adapter: "openai"},
		},
		Routes: map[string][]config.Candidate{
			"alias-a": {{Provider: "anth", Model: "claude-up", Priority: 0}, {Provider: "oai", Model: "up-a", Priority: 1}},
		},
		Timeouts: Timeouts{Dial: time.Second, FirstToken: 20 * time.Second, ChunkIdle: 20 * time.Second},
		Pools: map[string]*keypool.Pool{
			"anth": keypool.NewPool([]keypool.KeyInput{{ID: "KA", Value: "k", Weight: 1}}),
			"oai":  keypool.NewPool([]keypool.KeyInput{{ID: "KB", Value: "k", Weight: 1}}),
		},
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	ts := httptest.NewServer(p.HandlerMessages())
	t.Cleanup(ts.Close)
	raw := `{"model":"alias-a","max_tokens":16,"messages":[{"role":"user","content":"hi"}]}`
	req, _ := http.NewRequestWithContext(t.Context(), http.MethodPost, ts.URL+"/v1/messages", strings.NewReader(raw))
	req.Header.Set("Content-Type", "application/json")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(res.Body)
	_ = res.Body.Close()
	if res.StatusCode == http.StatusOK {
		t.Fatalf("直通截断体不得按 200 成功交付,实际 200: %.80s", b)
	}
	if !strings.Contains(string(b), "all_candidates_failed") {
		t.Fatalf("截断应交候选循环耗尽出信封: %d %.120s", res.StatusCode, b)
	}
	if got := *anthWire.Load(); !strings.Contains(got, `"content":"hi"`) {
		t.Fatalf("本用例须走直通(原始体出站),实际出站 wire: %.200s", got)
	}
}
