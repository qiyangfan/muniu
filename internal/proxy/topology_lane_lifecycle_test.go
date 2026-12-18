package proxy

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/solvela/muniu/internal/adapter"
	"github.com/solvela/muniu/internal/config"
	"github.com/solvela/muniu/internal/keypool"
)

type topologyLaneObservation struct {
	target string
	auth   string
}

func TestNonChatLane_请求内固定拓扑快照(t *testing.T) {
	for _, lane := range []string{"embeddings", "images", "multimodal"} {
		t.Run(lane, func(t *testing.T) {
			responseBody := `{"data":[],"model":"upstream","usage":{"prompt_tokens":1,"total_tokens":1}}`
			path := "/embeddings"
			body := `{"model":"alias","input":"x"}`
			if lane == "images" {
				responseBody = `{"created":1,"data":[]}`
				path = "/images/generations"
				body = `{"model":"alias","prompt":"x"}`
			}
			if lane == "multimodal" {
				responseBody = `{"output":{"embeddings":[]},"usage":{"input_tokens":1,"total_tokens":1}}`
				path = multimodalPath
				body = `{"model":"alias","input":{"contents":[{"text":"x"}]}}`
			}
			routeModel := "upstream"
			if lane == "multimodal" {
				routeModel = "qwen3-vl-embedding"
			}

			oldRequests := make(chan topologyLaneObservation, 2)
			newRequests := make(chan topologyLaneObservation, 2)
			proxyRequests := make(chan topologyLaneObservation, 2)
			newServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				newRequests <- topologyLaneObservation{target: r.URL.Path, auth: r.Header.Get("Authorization")}
				_, _ = io.WriteString(w, responseBody)
			}))
			defer newServer.Close()
			oldServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				oldRequests <- topologyLaneObservation{target: r.URL.Path, auth: r.Header.Get("Authorization")}
				_, _ = io.WriteString(w, responseBody)
			}))
			defer oldServer.Close()
			proxyServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				proxyRequests <- topologyLaneObservation{target: r.URL.String(), auth: r.Header.Get("Authorization")}
				_, _ = io.WriteString(w, responseBody)
			}))
			defer proxyServer.Close()

			adapterType := "openai"
			oldProvider := config.Provider{
				Name: "provider", Adapter: adapterType, BaseURL: oldServer.URL,
				Weight: 1, Keys: []config.KeyRef{{Env: "OLD_KEY", Weight: 1}},
			}
			if lane == "multimodal" {
				adapterType = "qwen"
				oldProvider.Adapter = adapterType
				oldProvider.NativeMultimodalEmbeddingsURL = oldServer.URL + multimodalPath
			}
			newProvider := config.Provider{
				Name: "provider", Adapter: adapterType, BaseURL: newServer.URL, ProxyURL: proxyServer.URL,
				Weight: 1, Keys: []config.KeyRef{{Env: "NEW_KEY", Weight: 1}},
			}
			if lane == "multimodal" {
				newProvider.NativeMultimodalEmbeddingsURL = newServer.URL + multimodalPath
			}

			makeAdapter := func(provider config.Provider) (adapter.Adapter, error) {
				if provider.Adapter == "qwen" {
					return adapter.For(provider.Adapter, provider.BaseURL, "", adapter.Options{
						NativeMultimodalEmbeddingURL: provider.NativeMultimodalEmbeddingsURL,
					})
				}
				return adapter.NewOpenAI(provider.BaseURL, ""), nil
			}
			oldAdapter, err := makeAdapter(oldProvider)
			if err != nil {
				t.Fatal(err)
			}
			registry := adapter.NewRegistry()
			registry.Register("provider", oldAdapter)
			proxy := New(Config{
				Registry:  registry,
				Providers: []config.Provider{oldProvider},
				Routes: map[string][]config.Candidate{
					"alias": {{Provider: "provider", Model: routeModel, Weight: 1}},
				},
				Pools: map[string]*keypool.Pool{
					"provider": keypool.NewPool([]keypool.KeyInput{{ID: "old", Value: "old-key", Weight: 1}}),
				},
				Timeouts: Timeouts{Dial: time.Second, FirstToken: time.Second},
				RandIntn: func(int) int { return 0 },
				Logger:   slog.New(slog.NewTextHandler(io.Discard, nil)),
			})
			proxy.client = &http.Client{Transport: &http.Transport{}}
			t.Cleanup(proxy.client.CloseIdleConnections)
			proxy.laneAttemptHook = func(provider string) {
				if provider != "provider" {
					t.Errorf("attempt 渠道异常: %q", provider)
				}
				_, replaceErr := proxy.ReplaceTopology(Config{
					Providers: []config.Provider{newProvider},
					Routes: map[string][]config.Candidate{
						"alias": {{Provider: "provider", Model: routeModel, Weight: 1}},
					},
				}, func(provider config.Provider) (*keypool.Pool, adapter.Adapter, error) {
					newAdapter, buildErr := makeAdapter(provider)
					return keypool.NewPool([]keypool.KeyInput{{ID: "new", Value: "new-key", Weight: 1}}), newAdapter, buildErr
				})
				if replaceErr != nil {
					t.Errorf("拓扑热替换失败: %v", replaceErr)
				}
			}

			var handler http.Handler
			switch lane {
			case "embeddings":
				handler = proxy.HandlerEmbeddings()
			case "images":
				handler = proxy.HandlerImages()
			default:
				handler = proxy.HandlerMultimodalEmbeddings()
			}
			request := httptest.NewRequestWithContext(context.Background(), http.MethodPost, path, strings.NewReader(body))
			recorder := httptest.NewRecorder()
			handler.ServeHTTP(recorder, request)

			if recorder.Code != http.StatusOK {
				t.Fatalf("请求失败: status=%d body=%s", recorder.Code, recorder.Body.String())
			}
			if len(oldRequests) != 1 {
				if len(proxyRequests) != 0 {
					t.Fatalf("观察到旧 key 与新快照 client 混用: %+v", <-proxyRequests)
				}
				t.Fatalf("在途请求应使用入口快照的上游，命中数=%d", len(oldRequests))
			}
			oldRequest := <-oldRequests
			if oldRequest.target != path || oldRequest.auth != "Bearer old-key" {
				t.Fatalf("旧快照请求不符: %+v", oldRequest)
			}
			if got := len(proxyRequests); got != 0 {
				t.Fatalf("在途请求混用了新快照的代理 client，命中数=%d", got)
			}
			if got := len(newRequests); got != 0 {
				t.Fatalf("在途请求混用了新快照的 adapter，命中数=%d", got)
			}
		})
	}
}
