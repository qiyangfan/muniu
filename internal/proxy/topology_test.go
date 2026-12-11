package proxy

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/solvela/muniu/internal/adapter"
	"github.com/solvela/muniu/internal/config"
	"github.com/solvela/muniu/internal/keypool"
	"github.com/solvela/muniu/internal/testkit"
)

// 拓扑热替换管道测试：池保留语义、校验拒绝、替换生效、构建失败回滚。

func topoConfig(name, baseURL string) Config {
	prov := config.Provider{
		Name: name, Adapter: "openai", BaseURL: baseURL, Weight: 1,
		Keys: []config.KeyRef{{Env: name + "_KEY", Weight: 1}},
	}
	pool := keypool.NewPool([]keypool.KeyInput{{ID: name + "-K1", Value: "sk-" + name, Weight: 1}})
	return Config{
		Providers: []config.Provider{prov},
		Routes: map[string][]config.Candidate{
			"m1": {{Provider: name, Model: "model-x", Priority: 1, Weight: 1}},
		},
		Pools: map[string]*keypool.Pool{name: pool},
	}
}

func buildOK(prov config.Provider) (*keypool.Pool, adapter.Adapter, error) {
	pool := keypool.NewPool([]keypool.KeyInput{
		{ID: prov.Name + "-K2", Value: "sk-new-" + prov.Name, Weight: 1},
	})
	return pool, adapter.NewOpenAI("http://"+prov.Name+".test", ""), nil
}

func TestTopology_InitialSnapshotFromNew(t *testing.T) {
	cfg := topoConfig("alpha", "http://alpha")
	p := New(cfg)
	providers, pools := p.Topology()
	if len(providers) != 1 || providers[0].Name != "alpha" {
		t.Fatalf("初始快照 providers 异常: %v", providers)
	}
	if pools["alpha"] == nil {
		t.Fatal("初始快照缺 alpha 池")
	}
	if _, ok := p.topo.Load().routes["m1"]; !ok {
		t.Fatal("初始快照缺 m1 路由")
	}
}

func TestTopology_原生向量URL变更触发原子替换(t *testing.T) {
	initial := topoConfig("alpha", "http://alpha")
	initial.Providers[0].Adapter = "qwen"
	initial.Providers[0].NativeMultimodalEmbeddingsURL = "https://alpha/native-v1"
	p := New(initial)
	oldPool := p.topo.Load().pools["alpha"]

	next := topoConfig("alpha", "http://alpha")
	next.Providers[0].Adapter = "qwen"
	next.Providers[0].NativeMultimodalEmbeddingsURL = "https://alpha/native-v2"
	called := 0
	stats, err := p.ReplaceTopology(next, func(prov config.Provider) (*keypool.Pool, adapter.Adapter, error) {
		called++
		if prov.NativeMultimodalEmbeddingsURL != "https://alpha/native-v2" {
			t.Fatalf("构建回调未收到新 URL: %+v", prov)
		}
		return keypool.NewPool([]keypool.KeyInput{{ID: "new", Value: "new", Weight: 1}}), adapter.NewOpenAI(prov.BaseURL, ""), nil
	})
	if err != nil || called != 1 || stats.Created != 1 || stats.Reused != 0 {
		t.Fatalf("URL 变更应重建 provider 快照: stats=%+v called=%d err=%v", stats, called, err)
	}
	providers, pools := p.Topology()
	if providers[0].NativeMultimodalEmbeddingsURL != "https://alpha/native-v2" || pools["alpha"] == oldPool {
		t.Fatalf("新快照未原子生效: provider=%+v", providers[0])
	}
}

func TestTopology_Replace_CreatedAndReplaced(t *testing.T) {
	cfg := topoConfig("alpha", "http://alpha")
	p := New(cfg)
	oldPool := func() *keypool.Pool { s := p.topo.Load(); return s.pools["alpha"] }()

	// 替换：alpha 换 base_url，配置变更导致池与适配器重建，并新增 beta。
	next := topoConfig("alpha", "http://alpha-v2")
	beta := topoConfig("beta", "http://beta")
	next.Providers = append(next.Providers, beta.Providers...)
	next.Routes["m2"] = []config.Candidate{{Provider: "beta", Model: "model-y", Priority: 1}}

	stats, err := p.ReplaceTopology(next, buildOK)
	if err != nil {
		t.Fatalf("替换失败: %v", err)
	}
	if stats.Created != 2 || stats.Reused != 0 || stats.Removed != 0 {
		t.Fatalf("统计异常: %+v", stats)
	}
	s := p.topo.Load()
	if s.pools["alpha"] == oldPool {
		t.Fatal("配置变更的 provider 池应重建,却复用了旧池")
	}
	if _, ok := s.routes["m2"]; !ok {
		t.Fatal("新路由未生效")
	}
}

func TestTopology_Replace_UnchangedProviderKeepsRuntimePool(t *testing.T) {
	cfg := topoConfig("alpha", "http://alpha")
	p := New(cfg)
	oldPool := func() *keypool.Pool { s := p.topo.Load(); return s.pools["alpha"] }()

	// alpha 配置逐字未变，仅追加一个新路由：池必须复用，冷却与 EMA 运行态无损。
	next := topoConfig("alpha", "http://alpha")
	next.Routes["m2"] = []config.Candidate{{Provider: "alpha", Model: "model-y", Priority: 2}}
	stats, err := p.ReplaceTopology(next, buildOK)
	if err != nil {
		t.Fatalf("替换失败: %v", err)
	}
	if stats.Reused != 1 {
		t.Fatalf("未变 provider 应复用池,统计: %+v", stats)
	}
	if s := p.topo.Load(); s.pools["alpha"] != oldPool {
		t.Fatal("配置未变的 provider 池指针应保持(运行态无损)")
	}
}

func TestTopology_Replace_RemovedProvider(t *testing.T) {
	cfg := topoConfig("alpha", "http://alpha")
	beta := topoConfig("beta", "http://beta")
	cfg.Providers = append(cfg.Providers, beta.Providers...)
	cfg.Routes["m2"] = []config.Candidate{{Provider: "beta", Model: "model-y", Priority: 1}}
	p := New(cfg)

	stats, err := p.ReplaceTopology(topoConfig("alpha", "http://alpha"), buildOK)
	if err != nil {
		t.Fatalf("替换失败: %v", err)
	}
	if stats.Removed != 1 {
		t.Fatalf("消失的 provider 应计入 Removed: %+v", stats)
	}
	if _, ok := p.topo.Load().routes["m2"]; ok {
		t.Fatal("被移除 provider 的路由应不可达")
	}
}

func TestTopology_Replace_RejectInvalid(t *testing.T) {
	cfg := topoConfig("alpha", "http://alpha")
	p := New(cfg)

	// 空路由拒绝
	if _, err := p.ReplaceTopology(Config{}, buildOK); err == nil {
		t.Fatal("空路由应被拒绝")
	}
	// 候选引用未定义 provider 拒绝
	bad := topoConfig("alpha", "http://alpha")
	bad.Routes["m9"] = []config.Candidate{{Provider: "ghost", Model: "m", Priority: 1}}
	if _, err := p.ReplaceTopology(bad, buildOK); err == nil {
		t.Fatal("候选引用未定义 provider 应被拒绝")
	}
	// 池构建失败拒绝：buildPool 报错则整体回滚。
	failing := topoConfig("alpha", "http://alpha-v3")
	beta := topoConfig("beta", "http://beta")
	failing.Providers = append(failing.Providers, beta.Providers...)
	failing.Routes["m2"] = []config.Candidate{{Provider: "beta", Model: "model-y", Priority: 1}}
	if _, err := p.ReplaceTopology(failing, func(prov config.Provider) (*keypool.Pool, adapter.Adapter, error) {
		if prov.Name == "beta" {
			return nil, nil, errors.New("env 缺失")
		}
		return buildOK(prov)
	}); err == nil {
		t.Fatal("池构建失败应整体拒绝替换")
	}
	// 上述拒绝后旧快照原封不动，含 alpha 运行态。
	s := p.topo.Load()
	if _, ok := s.routes["m1"]; !ok || s.pools["alpha"] == nil {
		t.Fatal("拒绝替换后旧快照必须保持")
	}
}

// TestTopology_Replace_RejectsOutOfIntDomain 数值域守门：weight/priority 超出数据面 int 域时
// 必须整体拒绝且旧快照保持，failover 加权累加为 int 运算，超域巨值溢出为负会使加权随机失效。
func TestTopology_Replace_RejectsOutOfIntDomain(t *testing.T) {
	cfg := topoConfig("alpha", "http://alpha")
	p := New(cfg)

	huge := int(math.MaxInt32) + 1
	next := topoConfig("alpha", "http://alpha-v2")
	next.Providers[0].Weight = huge // provider weight 超域
	if _, err := p.ReplaceTopology(next, buildOK); err == nil {
		t.Fatal("provider weight 超 int 域应拒绝替换")
	}

	next2 := topoConfig("alpha", "http://alpha-v2")
	next2.Providers[0].Priority = -1 // priority 负值与 YAML validate 同规拒绝
	if _, err := p.ReplaceTopology(next2, buildOK); err == nil {
		t.Fatal("provider priority 负值应拒绝替换")
	}

	next3 := topoConfig("alpha", "http://alpha-v2")
	next3.Routes["m1"] = []config.Candidate{{Provider: "alpha", Model: "model-x", Priority: 1, Weight: huge}}
	if _, err := p.ReplaceTopology(next3, buildOK); err == nil {
		t.Fatal("candidate weight 超 int 域应拒绝替换")
	}

	// 三次拒绝后旧快照原封不动
	s := p.topo.Load()
	if s.pools["alpha"] == nil || s.providers[0].BaseURL != "http://alpha" {
		t.Fatal("拒绝替换后旧快照必须保持")
	}
}

// TestReplaceTopology_控制面载荷沿用代理声明 评审 R1/R6:控制面拓扑载荷不含 proxy_url
// 字段,InheritProxy=true 时入站空声明沿用旧值并物化进快照(数据面/探针面同源);
// 配置文件源(InheritProxy=false)显式清空即时生效。client 迁移:URL 同→同实例。
func TestReplaceTopology_控制面载荷沿用代理声明(t *testing.T) {
	upA := testkit.StartJSONUpstream(t, 200, "{}")
	rp := newRecordingProxy(t)
	reg := adapter.NewRegistry()
	reg.Register("pa", adapter.NewOpenAI(upA.URL(), "sk-a"))

	newProxyWith := func(providers []config.Provider) *Proxy {
		p := New(Config{
			Registry:  reg,
			Providers: providers,
			Routes:    map[string][]config.Candidate{"alias-a": {{Provider: "pa", Model: "m", Priority: 0}}},
			Timeouts:  defTimeouts(),
			Pools: map[string]*keypool.Pool{
				"pa": keypool.NewPool([]keypool.KeyInput{{ID: "KA", Value: "sk-a", Weight: 1}}),
			},
			Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		})
		return p
	}
	replace := func(p *Proxy, providers []config.Provider, inherit bool) {
		if _, err := p.ReplaceTopology(Config{
			Providers:    providers,
			Routes:       map[string][]config.Candidate{"alias-a": {{Provider: "pa", Model: "m", Priority: 0}}},
			InheritProxy: inherit,
		}, func(prov config.Provider) (*keypool.Pool, adapter.Adapter, error) {
			ad, _ := reg.Get(prov.Name)
			return keypool.NewPool([]keypool.KeyInput{{ID: "KA", Value: "sk-a", Weight: 1}}), ad, nil
		}); err != nil {
			t.Fatalf("替换被拒: %v", err)
		}
	}

	// 控制面源:首次同步载荷不含 proxy_url → 沿用旧声明并物化,client 同实例
	p := newProxyWith([]config.Provider{{Name: "pa", Adapter: "openai", BaseURL: upA.URL(), Weight: 1, ProxyURL: rp.URL}})
	before := p.clientFor(p.topo.Load(), "pa")
	replace(p, []config.Provider{{Name: "pa", Adapter: "openai", BaseURL: upA.URL(), Weight: 1}}, true)
	snap := p.topo.Load()
	if snap.providers[0].ProxyURL != rp.URL {
		t.Fatalf("控制面沿用应物化进快照: %q", snap.providers[0].ProxyURL)
	}
	if after := p.clientFor(snap, "pa"); after != before {
		t.Fatal("沿用分支 client 必须同实例复用")
	}

	// 配置文件源(SIGHUP):显式清空 proxy_url → 即时生效回默认 client(评审 R1 语义)
	p2 := newProxyWith([]config.Provider{{Name: "pa", Adapter: "openai", BaseURL: upA.URL(), Weight: 1, ProxyURL: rp.URL}})
	replace(p2, []config.Provider{{Name: "pa", Adapter: "openai", BaseURL: upA.URL(), Weight: 1}}, false)
	snap2 := p2.topo.Load()
	if snap2.providers[0].ProxyURL != "" {
		t.Fatalf("配置源显式清空不得被沿用吞掉: %q", snap2.providers[0].ProxyURL)
	}
	if _, has := snap2.clients["pa"]; has {
		t.Fatal("清空后不得残留代理 client")
	}
}

func TestProvidersEqual_Auth与账号引用参与比较(t *testing.T) {
	base := config.Provider{
		Name: "co", Adapter: "anthropic", BaseURL: "https://u", Auth: "bearer", Weight: 1,
		Keys: []config.KeyRef{{Env: "K1", Weight: 1}},
	}
	sameAuth := base

	// 全同 → 复用
	if !providersEqual(base, sameAuth) {
		t.Fatal("全同 provider 应判等(池运行态复用)")
	}
	// auth 变更(bearer→oauth)必须判不等,否则复用分支静默吞掉声明变更(适配器仍是旧形态)
	oauth := base
	oauth.Auth = adapter.AuthOAuth
	if providersEqual(base, oauth) {
		t.Fatal("auth 变更必须判不等(评审 A1 同款:复用分支吞声明变更)")
	}
	// key 成员 env↔account 变更判不等
	acct := base
	acct.Auth = adapter.AuthOAuth
	acct.Keys = []config.KeyRef{{Account: "acc-1", Weight: 1}}
	if providersEqual(base, acct) {
		t.Fatal("keys 账号引用变更必须判不等")
	}
}

func TestBuildAuthModes_仅oauth渠道入表(t *testing.T) {
	m := buildAuthModes([]config.Provider{
		{Name: "a", Auth: ""},
		{Name: "b", Auth: adapter.AuthBearer},
		{Name: "c", Auth: adapter.AuthOAuth},
	})
	if len(m) != 1 || m["c"] != adapter.AuthOAuth {
		t.Fatalf("仅 oauth 渠道入表: %+v", m)
	}
}

func TestNewSnapshot_引导路径authModes与热替换同源(t *testing.T) {
	// C2 同类对齐:New 引导快照不落 authModes 则启动路径 lane 收窄失灵,热替换路径却生效
	reg := adapter.NewRegistry()
	reg.Register("co", adapter.NewOpenAI("https://u", "k"))
	p := New(Config{
		Registry: reg,
		Providers: []config.Provider{{
			Name: "co", Adapter: "anthropic", BaseURL: "https://u", Auth: adapter.AuthOAuth,
			Keys: []config.KeyRef{{Account: "acc-1", Weight: 1}},
		}},
		Routes: map[string][]config.Candidate{
			"emb": {{Provider: "co", Model: "m", Priority: 0}},
		},
		Timeouts: defTimeouts(),
		Pools: map[string]*keypool.Pool{
			"co": keypool.NewPool([]keypool.KeyInput{{ID: "acc-1", Value: "at", Weight: 1}}),
		},
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if p.topo.Load().authModes["co"] != adapter.AuthOAuth {
		t.Fatal("引导快照必须携带 authModes(与 ReplaceTopology 同源)")
	}
}

func TestReplaceTopology_auth共享校验拒绝(t *testing.T) {
	// 控制面拓扑源零 auth 校验的跨源劈叉根修钉子(评审域一 P1):openai 适配器 + auth=oauth
	// 的载荷必须被拒(否则 buildAuthModes 标记 oauth 而适配器实际持静态 key,跨 lane 语义劈叉)
	reg := adapter.NewRegistry()
	p := New(Config{Registry: reg, Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		Timeouts: defTimeouts(), OAuth: config.OAuthCfg{
			AuthorizeURL: "https://s/authorize", TokenURL: "https://s/token",
			ClientID: "cid", CallbackURL: "http://127.0.0.1:8787/cb",
		}})
	_, err := p.ReplaceTopology(Config{
		Providers: []config.Provider{{
			Name: "bad", Adapter: "openai", BaseURL: "https://u", Auth: adapter.AuthOAuth,
			Keys: []config.KeyRef{{Account: "acc-1", Weight: 1}},
		}},
		Routes: map[string][]config.Candidate{
			"a": {{Provider: "bad", Model: "m", Priority: 0}},
		},
	}, func(prov config.Provider) (*keypool.Pool, adapter.Adapter, error) {
		return keypool.NewPool(nil), adapter.NewOpenAI(prov.BaseURL, "k"), nil
	})
	if err == nil || !strings.Contains(err.Error(), "auth 声明非法") {
		t.Fatalf("控制面拓扑 auth 非法载荷应被拒: %v", err)
	}
	// 渠道内重复账号引用同拒
	_, err = p.ReplaceTopology(Config{
		Providers: []config.Provider{{
			Name: "co", Adapter: "anthropic", BaseURL: "https://u", Auth: adapter.AuthOAuth,
			Keys: []config.KeyRef{{Account: "acc-1", Weight: 1}, {Account: "acc-1", Weight: 1}},
		}},
		Routes: map[string][]config.Candidate{
			"a": {{Provider: "co", Model: "m", Priority: 0}},
		},
	}, func(prov config.Provider) (*keypool.Pool, adapter.Adapter, error) {
		return keypool.NewPool(nil), adapter.NewOpenAI(prov.BaseURL, "k"), nil
	})
	if err == nil || !strings.Contains(err.Error(), "账号引用重复") {
		t.Fatalf("重复账号引用拓扑应被拒: %v", err)
	}
}

func TestReplaceTopology_quota声明校验拒绝(t *testing.T) {
	// quota/key_strategy 声明共享校验两源同判钉子:控制面拓扑载荷不经 YAML 校验,
	// 缺此门则值域契约只在文件源生效(与 auth 共享校验同因)
	reg := adapter.NewRegistry()
	p := New(Config{Registry: reg, Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		Timeouts: defTimeouts()})
	build := func(prov config.Provider) (*keypool.Pool, adapter.Adapter, error) {
		return keypool.NewPool(nil), adapter.NewOpenAI(prov.BaseURL, "k"), nil
	}
	// 非法 quota kind
	_, err := p.ReplaceTopology(Config{
		Providers: []config.Provider{{Name: "bad", Adapter: "openai", BaseURL: "https://u",
			Keys: []config.KeyRef{{Env: "K", Weight: 1}}, Quota: &config.ProviderQuota{Kind: "codex"}}},
		Routes: map[string][]config.Candidate{
			"a": {{Provider: "bad", Model: "m", Priority: 0}},
		},
	}, build)
	if err == nil || !strings.Contains(err.Error(), "quota 声明非法") {
		t.Fatalf("控制面拓扑非法 quota kind 应被拒: %v", err)
	}
	// 配对错误:bearer anthropic 声明 claude-oauth
	_, err = p.ReplaceTopology(Config{
		Providers: []config.Provider{{Name: "bad", Adapter: "anthropic", BaseURL: "https://u",
			Auth: adapter.AuthBearer, Keys: []config.KeyRef{{Env: "K", Weight: 1}},
			Quota: &config.ProviderQuota{Kind: config.QuotaKindClaudeOAuth}}},
		Routes: map[string][]config.Candidate{
			"a": {{Provider: "bad", Model: "m", Priority: 0}},
		},
	}, build)
	if err == nil || !strings.Contains(err.Error(), "auth: oauth") {
		t.Fatalf("控制面拓扑 quota 配对错误应被拒: %v", err)
	}
	// 非法 key_strategy
	_, err = p.ReplaceTopology(Config{
		Providers: []config.Provider{{Name: "bad", Adapter: "openai", BaseURL: "https://u",
			Keys: []config.KeyRef{{Env: "K", Weight: 1}}, KeyStrategy: "fastest"}},
		Routes: map[string][]config.Candidate{
			"a": {{Provider: "bad", Model: "m", Priority: 0}},
		},
	}, build)
	if err == nil || !strings.Contains(err.Error(), "key_strategy 非法") {
		t.Fatalf("控制面拓扑非法 key_strategy 应被拒: %v", err)
	}
}

func TestQuotaPassiveCapture_仅接受2xx响应(t *testing.T) {
	calls := 0
	p := &Proxy{}
	m := &meterState{quotaCapture: func(http.Header) { calls++ }}
	for _, status := range []int{http.StatusOK, http.StatusCreated, 299} {
		h := make(http.Header)
		h.Set("anthropic-ratelimit-unified-status", "allowed")
		p.captureQuotaHeaders(m, &http.Response{StatusCode: status, Header: h})
	}
	if calls != 3 {
		t.Fatalf("所有 2xx 响应的额度头都应捕获: calls=%d", calls)
	}
	for _, status := range []int{199, http.StatusMultipleChoices, http.StatusBadRequest} {
		h := make(http.Header)
		h.Set("anthropic-ratelimit-unified-status", "allowed")
		p.captureQuotaHeaders(m, &http.Response{StatusCode: status, Header: h})
	}
	if calls != 3 {
		t.Fatalf("非 2xx 响应不得捕获额度头: calls=%d", calls)
	}
}

func TestQuotaPassiveCapture_oauth渠道头捕获(t *testing.T) {
	// ADR-0029 被动捕获:claude-oauth 渠道 2xx 响应头经观察者入池;捕获零响应字节改动、
	// 头缺失零调用、非声明渠道零调用
	reg := adapter.NewRegistry()
	headers := map[string]string{
		"anthropic-ratelimit-unified-status":         "allowed",
		"anthropic-ratelimit-unified-5h-utilization": "0.07",
		"anthropic-ratelimit-unified-5h-reset":       "1774933200",
		"anthropic-ratelimit-unified-7d-utilization": "0.53",
		"anthropic-ratelimit-unified-7d-reset":       "1775400000",
	}
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		for k, v := range headers {
			w.Header().Set(k, v)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"1","choices":[{"message":{"role":"assistant","content":"ok"}}]}`))
	}))
	t.Cleanup(up.Close)
	reg.Register("cl", adapter.NewOpenAI(up.URL, ""))
	type capture struct {
		provider, keyID string
		have            bool
		status          string
	}
	var got capture
	pool := keypool.NewPool([]keypool.KeyInput{{ID: "acc-1", Value: "at", Weight: 1}})
	p := New(Config{
		Registry: reg,
		Providers: []config.Provider{{
			Name: "cl", Adapter: "anthropic", BaseURL: up.URL, Auth: adapter.AuthOAuth,
			Keys:  []config.KeyRef{{Account: "acc-1", Weight: 1}},
			Quota: &config.ProviderQuota{Kind: config.QuotaKindClaudeOAuth},
		}},
		Routes: map[string][]config.Candidate{
			"emb": {{Provider: "cl", Model: "m", Priority: 0}},
		},
		Timeouts: defTimeouts(),
		Pools:    map[string]*keypool.Pool{"cl": pool},
		QuotaHeaders: func(provider, _, _ string, keyID string, h http.Header) {
			got = capture{provider: provider, keyID: keyID, have: true, status: h.Get("anthropic-ratelimit-unified-status")}
		},
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	ts := httptest.NewServer(p.Handler())
	t.Cleanup(ts.Close)
	req, _ := http.NewRequestWithContext(context.Background(), http.MethodPost,
		ts.URL+"/v1/chat/completions", strings.NewReader(`{"model":"emb","messages":[{"role":"user","content":"hi"}]}`))
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	// 响应字节零改动(unified 头只观察不透传给客户端也不改 body)
	if resp.Header.Get("anthropic-ratelimit-unified-5h-utilization") != "" {
		t.Fatal("网关不得向客户端透传 unified 头")
	}
	if string(b) != `{"id":"1","choices":[{"message":{"role":"assistant","content":"ok"}}]}` {
		t.Fatalf("捕获逻辑不得改变客户端响应体字节: %s", b)
	}
	// 捕获发生且携带渠道/成员身份
	if !got.have || got.provider != "cl" || got.keyID != "acc-1" || got.status != "allowed" {
		t.Fatalf("oauth 渠道 2xx 应触发捕获: %+v", got)
	}
}

func TestQuotaPassiveCapture_头缺失与非声明渠道零调用(t *testing.T) {
	// 头缺失:捕获零调用(零档案覆写);未声明 quota 的 oauth 渠道:同样零调用
	calls := 0
	newUp := func(withHeaders bool) *httptest.Server {
		return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			if withHeaders {
				w.Header().Set("anthropic-ratelimit-unified-5h-utilization", "0.1")
			}
			_, _ = w.Write([]byte(`{"id":"1","choices":[{"message":{"role":"assistant","content":"ok"}}]}`))
		}))
	}
	build := func(up *httptest.Server, declared bool) *Proxy {
		reg := adapter.NewRegistry()
		reg.Register("cl", adapter.NewOpenAI(up.URL, ""))
		prov := config.Provider{
			Name: "cl", Adapter: "anthropic", BaseURL: up.URL, Auth: adapter.AuthOAuth,
			Keys: []config.KeyRef{{Account: "acc-1", Weight: 1}},
		}
		if declared {
			prov.Quota = &config.ProviderQuota{Kind: config.QuotaKindClaudeOAuth}
		}
		return New(Config{
			Registry:  reg,
			Providers: []config.Provider{prov},
			Routes: map[string][]config.Candidate{
				"emb": {{Provider: "cl", Model: "m", Priority: 0}},
			},
			Timeouts:     defTimeouts(),
			Pools:        map[string]*keypool.Pool{"cl": keypool.NewPool([]keypool.KeyInput{{ID: "acc-1", Weight: 1}})},
			QuotaHeaders: func(string, string, string, string, http.Header) { calls++ },
			Logger:       slog.New(slog.NewTextHandler(io.Discard, nil)),
		})
	}
	// 声明渠道但头缺失 → 零调用
	upNoHdr := newUp(false)
	t.Cleanup(upNoHdr.Close)
	ts := httptest.NewServer(build(upNoHdr, true).Handler())
	t.Cleanup(ts.Close)
	post := func() {
		req, _ := http.NewRequestWithContext(context.Background(), http.MethodPost,
			ts.URL+"/v1/chat/completions", strings.NewReader(`{"model":"emb","messages":[{"role":"user","content":"hi"}]}`))
		req.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
	}
	post()
	if calls != 0 {
		t.Fatalf("头缺失不得触发捕获: %d", calls)
	}
	// 未声明 quota 渠道带头 → 同样零调用(声明制)
	upHdr := newUp(true)
	t.Cleanup(upHdr.Close)
	ts2 := httptest.NewServer(build(upHdr, false).Handler())
	t.Cleanup(ts2.Close)
	post()
	if calls != 0 {
		t.Fatalf("未声明 quota 渠道不得触发捕获: %d", calls)
	}
}
