// middleware 契约测试补遗：鉴权头适配（Anthropic x-api-key / Gemini x-goog-api-key 与 ?key= 剥离）、
// statusWriter 的 Flush/Unwrap 穿透与 panic 值序列化兜底分支。
package server

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestAdaptAnthropicKey_补Bearer已有不覆盖路径外不动(t *testing.T) {
	var got string
	h := AdaptAnthropicKey(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		got = r.Header.Get("Authorization")
	}))
	rec := httptest.NewRecorder()

	req := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/v1/messages", nil)
	req.Header.Set("X-Api-Key", "sk-ant")
	h.ServeHTTP(rec, req)
	if got != "Bearer sk-ant" {
		t.Fatalf("缺失 Authorization 时应从 x-api-key 补写,实际 %q", got)
	}

	req = httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/v1/messages", nil)
	req.Header.Set("Authorization", "Bearer orig")
	req.Header.Set("X-Api-Key", "sk-ant")
	h.ServeHTTP(rec, req)
	if got != "Bearer orig" {
		t.Fatalf("已有 Authorization 不得覆盖,实际 %q", got)
	}

	req = httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/v1/chat/completions", nil)
	req.Header.Set("X-Api-Key", "sk-ant")
	h.ServeHTTP(rec, req)
	if got != "" {
		t.Fatalf("非 /v1/messages 路径不得补写,实际 %q", got)
	}
}

func TestAdaptGeminiKey_头优先参数兜底key剥离(t *testing.T) {
	var gotAuth, gotQuery string
	h := AdaptGeminiKey(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		gotQuery = r.URL.RawQuery
	}))
	rec := httptest.NewRecorder()

	// 头优先；?key= 剥离，其余查询参数保留
	req := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/v1beta/models/gemini-x:generateContent?key=qk&alt=sse", nil)
	req.Header.Set("X-Goog-Api-Key", "hk")
	h.ServeHTTP(rec, req)
	if gotAuth != "Bearer hk" {
		t.Fatalf("x-goog-api-key 头应补写 Bearer,实际 %q", gotAuth)
	}
	if strings.Contains(gotQuery, "key=") {
		t.Fatalf("?key= 必须剥离,实际查询串 %q", gotQuery)
	}
	if !strings.Contains(gotQuery, "alt=sse") {
		t.Fatalf("其余查询参数必须保留,实际 %q", gotQuery)
	}

	// 无头时 ?key= 兜底
	req = httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/v1beta/models/gemini-x:generateContent?key=qk", nil)
	h.ServeHTTP(rec, req)
	if gotAuth != "Bearer qk" {
		t.Fatalf("?key= 应兜底补写 Bearer,实际 %q", gotAuth)
	}
	if gotQuery != "" {
		t.Fatalf("?key= 兜底后同样必须剥离,实际 %q", gotQuery)
	}

	// 已有 Authorization 不覆盖，但 key 仍剥离（防泄漏优先于透传）
	req = httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/v1beta/models/gemini-x:generateContent?key=qk", nil)
	req.Header.Set("Authorization", "Bearer orig")
	h.ServeHTTP(rec, req)
	if gotAuth != "Bearer orig" {
		t.Fatalf("已有 Authorization 不得覆盖,实际 %q", gotAuth)
	}
	if gotQuery != "" {
		t.Fatalf("已有 Authorization 时 ?key= 仍必须剥离,实际 %q", gotQuery)
	}

	// 路径外零改动
	req = httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/v1/chat/completions?key=k", nil)
	h.ServeHTTP(rec, req)
	if gotAuth != "" || gotQuery != "key=k" {
		t.Fatalf("非 /v1beta 路径零改动,实际 auth=%q query=%q", gotAuth, gotQuery)
	}
}

// flushSpy 探针：记录 Flush 是否到达底层。
type flushSpy struct {
	http.ResponseWriter
	flushed bool
}

func (f *flushSpy) Flush() { f.flushed = true }

func TestAccessLog_Flush与ResponseController穿透(t *testing.T) {
	logger := testLogger(&bytes.Buffer{})
	spy := &flushSpy{ResponseWriter: httptest.NewRecorder()}
	h := AccessLog(logger)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if _, ok := w.(http.Flusher); !ok {
			t.Error("statusWriter 必须实现 http.Flusher，否则 SSE 逐事件冲刷静默退化")
		}
		_ = http.NewResponseController(w).Flush() // 经 Unwrap 穿透定位底层
	}))
	h.ServeHTTP(spy, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/", nil))
	if !spy.flushed {
		t.Fatal("Flush 必须穿透 statusWriter 到达底层 ResponseWriter")
	}
}

func TestTostring_error与不可序列化兜底(t *testing.T) {
	if tostring(errors.New("boom")) != "boom" {
		t.Fatalf("error 应取 Error() 文案,实际 %q", tostring(errors.New("boom")))
	}
	if tostring(make(chan int)) != "不可序列化的 panic 值" {
		t.Fatalf("不可序列化 panic 值应走兜底文案,实际 %q", tostring(make(chan int)))
	}
}
