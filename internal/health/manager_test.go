// Manager 级回归契约:探针 URL 尾斜杠归一、不支持探针的适配器静默跳过、
// 无 key 渠道被动降级到期转半开、移除渠道状态过期清理、管理面探针配置透出。
package health

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/solvela/muniu/internal/adapter"
)

// waitFor 轮询等待条件达成(Manager 循环异步,断言须等待)。
func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("条件未在时限内达成")
}

// countingUpstream 计数上游:记录命中数与最近请求路径。
type countingUpstream struct {
	srv      *httptest.Server
	hits     atomic.Int64
	lastPath atomic.Value
}

func newCountingUpstream() *countingUpstream {
	cu := &countingUpstream{}
	cu.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cu.hits.Add(1)
		cu.lastPath.Store(r.URL.Path)
		w.WriteHeader(200)
	}))
	return cu
}

// TestManager_探针URL尾斜杠归一 尾斜杠 base_url 在数据面被 adapter 层归一,
// 探针面必须同口径,否则拼出 //models 404 误熔断健康渠道。
func TestManager_探针URL尾斜杠归一(t *testing.T) {
	up := newCountingUpstream()
	defer up.srv.Close()
	m := NewManager(context.Background(), Options{
		Interval: 20 * time.Millisecond, Timeout: time.Second,
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		Sources: func() map[string]Channel {
			return map[string]Channel{"p": {
				Name: "p", Adapter: "openai", BaseURL: up.srv.URL + "/", FreeProbe: true,
				Keys: []ChannelKey{{ID: "k", Value: "v"}},
			}}
		},
	})
	m.Start()
	defer m.Close()
	waitFor(t, func() bool {
		providers, _ := m.Snapshot()
		return len(providers) == 1 && providers[0].LastProbeOK != nil && *providers[0].LastProbeOK
	})
	if got := up.lastPath.Load().(string); got != "/models" {
		t.Fatalf("探针路径应归一为 /models,实际 %q", got)
	}
}

// TestManager_未登记适配器静默跳过 未登记探针能力的适配器:
// 声明探针参数不得转化为每轮失败计数(否则误熔断健康渠道),应静默跳过、被动统计照常。
func TestManager_未登记适配器静默跳过(t *testing.T) {
	up := newCountingUpstream()
	defer up.srv.Close()
	m := NewManager(context.Background(), Options{
		Interval: 20 * time.Millisecond, Timeout: time.Second,
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		Sources: func() map[string]Channel {
			return map[string]Channel{"g": {
				Name: "g", Adapter: "unknown-adapter", BaseURL: up.srv.URL,
				FreeProbe: true, ProbeModel: "up-a",
				Keys: []ChannelKey{{ID: "k", Value: "v"}},
			}}
		},
	})
	m.Start()
	defer m.Close()
	// 5+ 个 tick 周期后:零探针请求、零探针结果(闸在 tick,任一层都不发)。
	deadline := time.Now().Add(200 * time.Millisecond)
	for time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if hits := up.hits.Load(); hits != 0 {
		t.Fatalf("不支持探针的适配器不得发起探针请求,实际 %d 次", hits)
	}
	providers, _ := m.Snapshot()
	if len(providers) != 1 || providers[0].LastProbeOK != nil {
		t.Fatalf("应无探针结果: %+v", providers)
	}
	// 管理面透出装配后的探针声明(spec:端点返回探针配置)。
	if !providers[0].FreeProbe || providers[0].ProbeModel != "up-a" {
		t.Fatalf("探针配置应如实透出: %+v", providers[0])
	}
}

// TestManager_无key渠道被动降级到期转半开 无 key 渠道零探针载体,但状态推进(open 计时到期
// 转半开)依赖周期 tick 触达——排除在 Sources 外会让被动降级永不试探恢复(永久熔断)。
func TestManager_无key渠道被动降级到期转半开(t *testing.T) {
	m := NewManager(context.Background(), Options{
		Interval: 20 * time.Millisecond, Timeout: time.Second,
		OpenFor: 40 * time.Millisecond, // 熔断计时极短,到期即转半开
		// 被动窗口:3 样本即判越线(全部失败);独立参数,不借 switch_*
		PassiveWindow: time.Minute, PassiveMinSamples: 3, PassiveRateMilli: 1000,
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		Sources: func() map[string]Channel {
			return map[string]Channel{"k": {Name: "k", Adapter: "openai", BaseURL: "http://127.0.0.1:1", FreeProbe: false}}
		},
	})
	m.Start()
	defer m.Close()
	for i := 0; i < 5; i++ {
		m.ProviderTraffic("k", true)
	}
	waitFor(t, func() bool { return m.Contracted("k") }) // 被动降级
	waitFor(t, func() bool {
		providers, _ := m.Snapshot()
		return len(providers) == 1 && providers[0].Phase == "half_open" && !m.Contracted("k")
	})
}

// TestManager_移除渠道状态过期清理 热替换移除的渠道不再有信号触达,
// 超期(10×间隔)后状态与被动窗口一并清理,防幽灵渠道永驻管理面。
func TestManager_移除渠道状态过期清理(t *testing.T) {
	present := atomic.Bool{}
	present.Store(true)
	m := NewManager(context.Background(), Options{
		Interval: 20 * time.Millisecond, Timeout: time.Second,
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		Sources: func() map[string]Channel {
			if !present.Load() {
				return map[string]Channel{}
			}
			return map[string]Channel{"gone": {Name: "gone", Adapter: "openai", BaseURL: "http://127.0.0.1:1", FreeProbe: false}}
		},
	})
	m.Start()
	defer m.Close()
	m.ProviderTraffic("gone", false) // 触达建态
	waitFor(t, func() bool {
		providers, _ := m.Snapshot()
		return len(providers) == 1
	})
	present.Store(false)
	waitFor(t, func() bool {
		providers, _ := m.Snapshot()
		return len(providers) == 0
	})
}

// TestManager_移除别名状态过期清理 热替换移除的别名,换道率窗口与触发态须随 GC 整体消失
// (别名键空间与渠道名不同源,旧实现只清渠道侧,别名视图残留幽灵条目)。
func TestManager_移除别名状态过期清理(t *testing.T) {
	m := NewManager(context.Background(), Options{
		Interval: 20 * time.Millisecond, Timeout: time.Second,
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		Sources: func() map[string]Channel {
			return map[string]Channel{}
		},
	})
	m.Start()
	defer m.Close()
	m.AliasRequest("m1") // 触达建态
	waitFor(t, func() bool {
		_, aliases := m.Snapshot()
		return len(aliases) == 1
	})
	waitFor(t, func() bool {
		_, aliases := m.Snapshot()
		return len(aliases) == 0 // 信号断流超 10×Interval,别名窗口应被 GC
	})
}

// TestManager_渠道出站client注入 声明代理渠道的探针必须经装配注入的 client 出站
// (标记头可证)——渠道代理覆盖探针面,与推理出站同口径;代理不可达计入探针失败计数。
func TestManager_渠道出站client注入(t *testing.T) {
	var seen atomic.Value
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen.Store(r.Header.Get("X-Outbound-Marker"))
		w.WriteHeader(http.StatusOK)
	}))
	defer up.Close()

	m := NewManager(context.Background(), Options{
		Interval: 20 * time.Millisecond, Timeout: time.Second,
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		Sources: func() map[string]Channel {
			return map[string]Channel{"p": {
				Name: "p", Adapter: "openai", BaseURL: up.URL, FreeProbe: true,
				Outbound: &http.Client{Transport: markerTransport{}},
				Keys:     []ChannelKey{{ID: "k", Value: "v"}},
			}}
		},
	})
	m.Start()
	defer m.Close()
	waitFor(t, func() bool {
		providers, _ := m.Snapshot()
		return len(providers) == 1 && providers[0].LastProbeOK != nil && *providers[0].LastProbeOK
	})
	if got, _ := seen.Load().(string); got != "1" {
		t.Fatalf("探针应经注入 client 出站(标记头缺失): %q", got)
	}
}

// markerTransport 出站标记传输层:证明请求确实走了注入的 client。
type markerTransport struct{}

func (markerTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	r.Header.Set("X-Outbound-Marker", "1")
	return http.DefaultTransport.RoundTrip(r)
}

// TestManager_oauth渠道探针三态头(评审域三 P1 根修钉子):anthropic oauth 渠道的免费探针
// 必须以 Bearer + 官方 beta 头出站——缺分支时探针以 x-api-key 发订阅 token,连续 401 误熔断
// 可用渠道且构成畸形凭据外呼。突变敏感:移除 probe.go 的 oauth 分支必红。
func TestManager_oauth渠道探针三态头(t *testing.T) {
	var gotAuth, gotBeta atomic.Value
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth.Store(r.Header.Get("Authorization"))
		gotBeta.Store(r.Header.Get("anthropic-beta"))
		gotXAPIKey := r.Header.Get("x-api-key")
		if gotXAPIKey != "" {
			gotAuth.Store("XAPIKEY:" + gotXAPIKey)
		}
		w.WriteHeader(200)
	}))
	defer up.Close()
	m := NewManager(context.Background(), Options{
		Interval: 20 * time.Millisecond, Timeout: time.Second,
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		Sources: func() map[string]Channel {
			return map[string]Channel{"co": {
				Name: "co", Adapter: "anthropic", BaseURL: up.URL, Auth: "oauth", FreeProbe: true,
				Keys: []ChannelKey{{ID: "acc-1", Value: "at-token"}},
			}}
		},
	})
	m.Start()
	defer m.Close()
	waitFor(t, func() bool {
		providers, _ := m.Snapshot()
		return len(providers) == 1 && providers[0].LastProbeOK != nil && *providers[0].LastProbeOK
	})
	if a, _ := gotAuth.Load().(string); a != "Bearer at-token" {
		t.Fatalf("oauth 渠道探针应 Bearer access token, got %q", a)
	}
	if b, _ := gotBeta.Load().(string); b != adapter.AuthOAuthBetaHeader {
		t.Fatalf("oauth 渠道探针应带官方 beta 头, got %q", b)
	}
}

// TestManager_半开并发名额 半开期只放行配置数量的试探;释放后可再次试探。
func TestManager_半开并发名额(t *testing.T) {
	m := NewManager(context.Background(), Options{HalfOpenMaxInflight: 1})
	m.mu.Lock()
	m.channels["p"] = &channelState{st: &ProviderState{Provider: "p", Phase: PhaseHalfOpen}}
	m.mu.Unlock()
	if !m.TrialAcquire("p") {
		t.Fatal("首个试探应放行")
	}
	if m.TrialAcquire("p") {
		t.Fatal("超过上限应拒绝")
	}
	m.TrialRelease("p")
	if !m.TrialAcquire("p") {
		t.Fatal("释放后应恢复放行")
	}
	m.TrialRelease("p")
}

// TestClose_双调幂等 Close 必须幂等:此前直接 close(m.stop),双调(正常关停与超时
// 兜底路径并发触发)会对已关闭通道二次 close panic;形态对齐 balance Service 的 stopOnce。
func TestClose_双调幂等(t *testing.T) {
	m := NewManager(context.Background(), Options{
		Interval: 20 * time.Millisecond, Timeout: time.Second,
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	m.Start()
	m.Close() // 首调:触发关停并等待循环退出
	done := make(chan struct{})
	go func() {
		m.Close() // 二调:不得 panic,且 done 已闭立即返回
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("二次 Close 未在预算内返回")
	}
}

func TestManager_Start幂等(t *testing.T) {
	m := NewManager(context.Background(), Options{Interval: time.Hour})
	m.Start()
	m.Start()
	m.Close()
}

func TestManager_启动前关闭立即返回(t *testing.T) {
	m := NewManager(context.Background(), Options{Timeout: time.Millisecond})
	done := make(chan struct{})
	go func() {
		m.Close()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(100 * time.Millisecond):
		t.Fatal("未启动的管理器关闭时不应等待超时")
	}
}
