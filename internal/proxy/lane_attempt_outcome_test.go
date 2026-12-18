package proxy

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/solvela/muniu/internal/adapter"
	"github.com/solvela/muniu/internal/config"
	"github.com/solvela/muniu/internal/health"
	"github.com/solvela/muniu/internal/keypool"
)

func TestNonChatLaneAttemptOutcome_成功与失败均回写(t *testing.T) {
	for _, lane := range []string{"embeddings", "images", "multimodal embeddings"} {
		for _, failed := range []bool{false, true} {
			name := "成功"
			if failed {
				name = "失败"
			}
			t.Run(lane+"/"+name, func(t *testing.T) {
				testNonChatLaneAttemptOutcome(t, lane, failed)
			})
		}
	}
}

func testNonChatLaneAttemptOutcome(t *testing.T, lane string, failed bool) {
	t.Helper()
	var hits atomic.Int64
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if failed {
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = io.WriteString(w, `{"error":{"message":"temporary failure"}}`)
			return
		}
		switch lane {
		case "embeddings":
			_, _ = io.WriteString(w, laneEmbOK)
		case "images":
			_, _ = io.WriteString(w, `{"data":[{"url":"https://example.test/image"}]}`)
		case "multimodal embeddings":
			_, _ = io.WriteString(w, `{"output":{"embeddings":[]},"usage":{"input_tokens":1}}`)
		}
	}))
	t.Cleanup(upstream.Close)

	provider, model := "openai", "upstream-model"
	registry := adapter.NewRegistry()
	registry.Register(provider, adapter.NewOpenAI(upstream.URL, ""))
	providers := []config.Provider(nil)
	if lane == "multimodal embeddings" {
		provider, model = "qwen", "qwen3-vl-embedding"
		endpoint := upstream.URL + multimodalPath
		qwen, err := adapter.For("qwen", "https://dashscope.invalid/v1", "",
			adapter.Options{NativeMultimodalEmbeddingURL: endpoint})
		if err != nil {
			t.Fatal(err)
		}
		registry = adapter.NewRegistry()
		registry.Register(provider, qwen)
		providers = []config.Provider{{
			Name: provider, Adapter: "qwen", NativeMultimodalEmbeddingsURL: endpoint,
		}}
	}

	pool := keypool.NewPool([]keypool.KeyInput{{ID: "key", Value: "secret", Weight: 1}})
	key := &keypool.Key{ID: "key", Value: "secret"}
	now := time.Now()
	pool.Report(key, keypool.OutcomeServerError, now, 0)
	pool.Report(key, keypool.OutcomeServerError, now, 0)
	hm := health.NewManager(context.Background(), health.Options{
		Logger:            slog.New(slog.NewTextHandler(io.Discard, nil)),
		PassiveWindow:     time.Minute,
		PassiveMinSamples: 1,
		PassiveRateMilli:  1000,
	})
	p := New(Config{
		Registry:  registry,
		Providers: providers,
		Routes: map[string][]config.Candidate{
			"alias": {{Provider: provider, Model: model, Weight: 1}},
		},
		Pools:    map[string]*keypool.Pool{provider: pool},
		Health:   hm,
		Timeouts: Timeouts{Dial: time.Second, FirstToken: time.Second},
		Logger:   laneTestLogger(),
	})

	var handler http.Handler
	var body string
	switch lane {
	case "embeddings":
		handler = p.HandlerEmbeddings()
		body = `{"model":"alias","input":"hello"}`
	case "images":
		handler = p.HandlerImages()
		body = `{"model":"alias","prompt":"hello"}`
	case "multimodal embeddings":
		handler = p.HandlerMultimodalEmbeddings()
		body = `{"model":"alias","input":{"contents":[{"text":"hello"}]}}`
	}
	recorder := httptest.NewRecorder()
	request := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/", strings.NewReader(body))
	handler.ServeHTTP(recorder, request)

	if hits.Load() != 1 {
		t.Fatalf("真实 attempt 次数=%d, want 1", hits.Load())
	}
	if !failed {
		if recorder.Code < http.StatusOK || recorder.Code >= http.StatusMultipleChoices {
			t.Fatalf("成功 attempt 返回 %d: %s", recorder.Code, recorder.Body.String())
		}
		pool.Report(key, keypool.OutcomeServerError, time.Now(), 0)
		pool.Report(key, keypool.OutcomeServerError, time.Now(), 0)
		if state := pool.StateOf("key", time.Now()); state != "healthy" {
			t.Fatalf("成功 attempt 应清零连续 5xx 计数,后续两次失败后状态=%s", state)
		}
		providers, _ := hm.Snapshot()
		if len(providers) != 1 || providers[0].Provider != provider || providers[0].Phase != "healthy" {
			t.Fatalf("成功 attempt 应写回渠道健康结果: %+v", providers)
		}
		return
	}
	if recorder.Code >= http.StatusOK && recorder.Code < http.StatusMultipleChoices {
		t.Fatalf("失败 attempt 不应返回成功状态: %d", recorder.Code)
	}
	if state := pool.StateOf("key", time.Now()); state != "cooldown" {
		t.Fatalf("失败 attempt 应回写第 3 次 5xx 并冷却 key,状态=%s", state)
	}
	if !hm.Contracted(provider) {
		t.Fatal("失败 attempt 应将渠道健康状态降级")
	}
}
