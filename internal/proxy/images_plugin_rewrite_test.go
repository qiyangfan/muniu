package proxy

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/solvela/muniu/internal/adapter"
	"github.com/solvela/muniu/internal/auth"
	"github.com/solvela/muniu/internal/config"
	"github.com/solvela/muniu/internal/keypool"
	"github.com/solvela/muniu/internal/metrics"
	"github.com/solvela/muniu/internal/testkit"
)

// images lane 插件改写 model 后的时序专项：images 的插件钩子在 routes/白名单校验
// 之前执行（与 embeddings/multimodal 的「先校验后插件」相反），校验对象是改写后的
// 最终别名。本测试锁定该契约——插件把请求改写到白名单外别名时必须在出站前被拦下，
// 上游零调用、插件恰好执行一次。
func TestImages_插件改写model后出站前拦截白名单外别名(t *testing.T) {
	metrics.SetEnabled(true)
	t.Cleanup(func() { metrics.SetEnabled(false) })
	reg := manualRegistry(t, "images-model-rewrite", testkit.FixtureModifyImageModel, 200)
	var calls int
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		_, _ = io.WriteString(w, `{"data":[{"url":"https://img.invalid/a.png"}]}`)
	}))
	defer up.Close()
	adreg := adapter.NewRegistry()
	adreg.Register("fake", adapter.NewOpenAI(up.URL, "sk-fake"))
	p := New(Config{
		Registry: adreg,
		Routes: map[string][]config.Candidate{
			"alias-a": {{Provider: "fake", Model: "up-a", Priority: 0}},
			"alias-b": {{Provider: "fake", Model: "up-a", Priority: 0}},
		},
		Pools: map[string]*keypool.Pool{
			"fake": keypool.NewPool([]keypool.KeyInput{{ID: "K", Value: "sk-test", Weight: 1}}),
		},
		Plugins:  reg,
		Timeouts: Timeouts{Dial: time.Second, FirstToken: time.Second},
	})
	r := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/v1/images/generations",
		strings.NewReader(`{"model":"alias-a","prompt":"a cat","n":1}`))
	r = r.WithContext(auth.WithKeyInfo(r.Context(), &auth.KeyInfo{AllowedModels: []string{"alias-a"}}))
	w := httptest.NewRecorder()
	p.HandlerImages().ServeHTTP(w, r)
	if w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), "model_not_allowed") || calls != 0 {
		t.Fatalf("插件改写到白名单外 alias-b 必须在出站前拦截: status=%d calls=%d body=%s", w.Code, calls, w.Body.String())
	}
	var rendered strings.Builder
	metrics.RenderTo(&rendered)
	if !strings.Contains(rendered.String(), `muniu_plugin_calls_total{plugin="images-model-rewrite",verdict="modified"} 1`) {
		t.Fatalf("插件必须只执行一次: %s", rendered.String())
	}
	// 留痕头契约：改写产物被白名单拒绝的 403 不得携带 X-Muniu-Plugin，避免改写已生效的歧义。
	if w.Header().Get(PluginModifiedHeader) != "" {
		t.Fatalf("被拒响应不得携带留痕头: %s", w.Header().Get(PluginModifiedHeader))
	}
}
