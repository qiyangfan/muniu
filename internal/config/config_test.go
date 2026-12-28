// config 测试：定位顺序、${VAR} 展开 fail-fast 一次报全、结构校验一次报全。
// muniu.example.yaml 是合法样例 fixture，必须永远通过。
package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/solvela/muniu/internal/adapter"
	"github.com/solvela/muniu/internal/metering"
)

func writeTemp(t *testing.T, content string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "muniu.yaml")
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

// minimalYAML 最小合法配置，仅 log.level 可变，定位顺序测试用。
func minimalYAML(level string) string {
	return `
log:
  level: ` + level + `
providers:
  - name: a
    adapter: openai
    base_url: "https://api.a.com/v1"
    keys:
      - env: K1
    weight: 10
model_routes:
  alias-a:
    - { provider: a, model: upstream-a, priority: 0 }
`
}

func TestLoad_合法样例fixture(t *testing.T) {
	cfg, err := Load("../../muniu.example.yaml")
	if err != nil {
		t.Fatalf("muniu.example.yaml 必须通过校验,实际报错: %v", err)
	}
	if len(cfg.Providers) != 2 {
		t.Fatalf("providers 数量不符: %d", len(cfg.Providers))
	}
	if cfg.Server.Addr != ":8787" {
		t.Fatalf("addr 解析不符: %q", cfg.Server.Addr)
	}
	if cfg.Server.Timeouts.Dial != 5 || cfg.Server.Timeouts.FirstToken != 60 || cfg.Server.Timeouts.ChunkIdle != 30 {
		t.Fatalf("超时三层解析不符: %+v", cfg.Server.Timeouts)
	}
	if d := cfg.Server.Timeouts.DialDuration(); d != 5*time.Second {
		t.Fatalf("DialDuration 换算不符: %v", d)
	}
	ds, ok := cfg.ProviderByName("deepseek")
	if !ok || ds.BaseURL != "https://api.deepseek.com/v1" || len(ds.Keys) != 1 {
		t.Fatalf("deepseek provider 解析不符: %+v %+v", ds, ok)
	}
	if cands := cfg.ModelRoutes["deepseek-chat"]; len(cands) != 1 || cands[0].Provider != "deepseek" || cands[0].Model != "deepseek-v4-flash" {
		t.Fatalf("model_routes 解析不符: %+v", cands)
	}
	if cfg.Pricing["gpt-4o-mini"].Currency != "USD" {
		t.Fatalf("pricing 解析不符: %+v", cfg.Pricing["gpt-4o-mini"])
	}
	if cfg.Log.Level != "info" || cfg.Log.Format != "json" {
		t.Fatalf("log 解析不符: %+v", cfg.Log)
	}
}

func TestLoad_定位优先级_flag高于环境变量高于默认(t *testing.T) {
	envFile := writeTemp(t, minimalYAML("warn"))
	flagFile := writeTemp(t, minimalYAML("debug"))
	dir := t.TempDir()

	t.Setenv("MUNIU_CONFIG", envFile)
	// flag 优先于 env
	cfg, err := Load(flagFile)
	if err != nil || cfg.Log.Level != "debug" {
		t.Fatalf("flag 定位失效: %v %+v", err, cfg)
	}
	// 无 flag 时回落 env
	cfg, err = Load("")
	if err != nil || cfg.Log.Level != "warn" {
		t.Fatalf("MUNIU_CONFIG 定位失效: %v %+v", err, cfg)
	}
	// 无 flag 无 env 时回落 ./muniu.yaml
	t.Setenv("MUNIU_CONFIG", "")
	if err := os.WriteFile(filepath.Join(dir, "muniu.yaml"), []byte(minimalYAML("error")), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Chdir(dir)
	cfg, err = Load("")
	if err != nil || cfg.Log.Level != "error" {
		t.Fatalf("./muniu.yaml 默认定位失效: %v %+v", err, cfg)
	}
}

func TestLoad_显式指定但文件不存在必须报错(t *testing.T) {
	if _, err := Load("/nonexistent/muniu.yaml"); err == nil {
		t.Fatal("显式指定不存在的配置必须报错(fail-fast)")
	}
}

func TestLoad_缺环境变量一次报全(t *testing.T) {
	p := writeTemp(t, `
providers:
  - name: a
    adapter: openai
    base_url: "https://api.a.com/v1"
    keys:
      - env: ${MUNIU_TEST_MISSING_A}
      - env: ${MUNIU_TEST_MISSING_B}
    weight: 10
`)
	_, err := Load(p)
	if err == nil {
		t.Fatal("缺环境变量必须报错")
	}
	for _, name := range []string{"MUNIU_TEST_MISSING_A", "MUNIU_TEST_MISSING_B"} {
		if !strings.Contains(err.Error(), name) {
			t.Fatalf("错误未列全缺失变量 %s: %v", name, err)
		}
	}
}

func TestLoad_环境变量展开生效(t *testing.T) {
	t.Setenv("MUNIU_TEST_SET_OK", "hello")
	p := writeTemp(t, `
storage:
  sqlite:
    path: "data/${MUNIU_TEST_SET_OK}.db"
providers:
  - name: a
    adapter: openai
    base_url: "https://api.a.com/v1"
    keys:
      - env: MUNIU_TEST_SET_OK
    weight: 10
model_routes:
  alias-a:
    - { provider: a, model: upstream-a, priority: 0 }
`)
	cfg, err := Load(p)
	if err != nil {
		t.Fatalf("展开后应通过: %v", err)
	}
	if cfg.Storage.SQLite.Path != "data/hello.db" {
		t.Fatalf("展开结果不符: %q", cfg.Storage.SQLite.Path)
	}
}

func TestLoad_校验错误一次报全(t *testing.T) {
	p := writeTemp(t, `
providers:
  - name: a
    adapter: unknown-adapter
    base_url: "not-a-url"
    keys:
      - env: K1
    weight: 0
    priority: -1
  - name: a
    adapter: openai
    base_url: "https://api.b.com/v1"
    keys: []
    weight: 10
model_routes:
  ghost-route:
    - { provider: no-such-provider, model: m, priority: 0 }
  empty-route: []
pricing:
  x:
    currency: EUR
    input: "1.00"
    output: "2.00"
`)
	_, err := Load(p)
	if err == nil {
		t.Fatal("多项问题必须报错")
	}
	// 一次性报全：以下每条问题都必须出现在同一次错误里
	for _, want := range []string{
		"not-a-url",        // 坏 URL
		"unknown-adapter",  // 适配器枚举
		"weight",           // weight 必须 >0
		"priority",         // priority 必须 ≥0
		"no-such-provider", // 悬空路由
		"empty-route",      // 空候选列表
		"keys",             // 空 key 列表
		"重名",               // provider 重名
		"EUR",              // 币种枚举
	} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("错误未一次性报全(缺 %q): %v", want, err)
		}
	}
}

func TestLoad_合法最小配置通过(t *testing.T) {
	p := writeTemp(t, `
providers:
  - name: a
    adapter: openai
    base_url: "https://api.a.com/v1"
    keys:
      - env: K1
    weight: 1
model_routes:
  alias-a:
    - { provider: a, model: upstream-a, priority: 0 }
`)
	if _, err := Load(p); err != nil {
		t.Fatalf("最小合法配置应通过: %v", err)
	}
}

func TestLoad_分时段倍率窗合法(t *testing.T) {
	cfg, err := Load(writeTemp(t, `
metering:
  fx_usd_cny_milli: 7200
pricing:
  deepseek-chat:
    currency: USD
    input: 0.44
    output: 1.32
    timezone: "+08:00"
    time_windows:
      - { window: "00:30-08:30", multiplier: "0.5" }
providers:
  - { name: a, adapter: openai, base_url: "https://api.a.com/v1", keys: [{ env: K1 }], weight: 10 }
model_routes:
  alias-a:
    - { provider: a, model: upstream-a, priority: 0 }
`))
	if err != nil {
		t.Fatalf("合法分时段配置应通过: %v", err)
	}
	pr := cfg.Pricing["deepseek-chat"]
	if pr.Timezone != "+08:00" || len(pr.TimeWindows) != 1 ||
		pr.TimeWindows[0].Window != "00:30-08:30" || pr.TimeWindows[0].Multiplier != "0.5" {
		t.Fatalf("分时段配置解析不符: %+v", pr)
	}
}

func TestLoad_分时段倍率窗非法一次列全(t *testing.T) {
	_, err := Load(writeTemp(t, `
pricing:
  a:
    currency: USD
    input: "0.44"
    output: "1.32"
    timezone: "Asia/Shanghai"
    time_windows:
      - { window: "25:00-26:00", multiplier: "0.5" }
  b:
    currency: USD
    input: "0.44"
    output: "1.32"
    time_windows:
      - { window: "00:30-08:30", multiplier: "0" }
      - { window: "08:00-08:00", multiplier: "1.5" }
providers:
  - { name: x, adapter: openai, base_url: "https://api.x.com/v1", keys: [{ env: K1 }], weight: 10 }
model_routes:
  alias-x:
    - { provider: x, model: upstream-x, priority: 0 }
`))
	if err == nil {
		t.Fatal("非法分时段配置必须拒绝")
	}
	for _, want := range []string{"pricing[a]", "非法时区", "pricing[b].time_windows[0].multiplier", "pricing[b].time_windows[1]"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("校验错误应一次列全(缺 %q): %v", want, err)
		}
	}
}

func TestLoad_插件配置缺省与解析(t *testing.T) {
	cfg := loadOK(t, `
plugins:
  - name: pii-masker
    path: ./plugins/pii_masker.wasm
    config:
      rules: phone
  - name: guard
    path: ./plugins/guard.wasm
    enabled: false
    fail_open: true
    timeout_ms: 200
    memory_limit_mib: 32
    pool_size: 4
providers:
  - { name: x, adapter: openai, base_url: "https://api.x.com/v1", keys: [{ env: K1 }], weight: 10 }
model_routes:
  alias-x:
    - { provider: x, model: upstream-x, priority: 0 }
`)
	if len(cfg.Plugins) != 2 {
		t.Fatalf("应解析 2 个插件,实际 %d", len(cfg.Plugins))
	}
	p0 := cfg.Plugins[0]
	if p0.Enabled == nil || *p0.Enabled != true {
		t.Fatalf("enabled 缺省应为 true: %+v", p0.Enabled)
	}
	if p0.TimeoutMs != 0 || p0.MemoryLimitMiB != 0 || p0.PoolSize != 0 {
		t.Fatalf("未配置的资源项应保持零值(由运行时取缺省): %+v", p0)
	}
	if p0.Config["rules"] != "phone" {
		t.Fatalf("config 透传不符: %+v", p0.Config)
	}
	p1 := cfg.Plugins[1]
	if *p1.Enabled != false || !p1.FailOpen || p1.TimeoutMs != 200 || p1.MemoryLimitMiB != 32 || p1.PoolSize != 4 {
		t.Fatalf("显式配置项解析不符: %+v", p1)
	}
}

func TestLoad_插件配置非法一次列全(t *testing.T) {
	_, err := Load(writeTemp(t, `
plugins:
  - { path: ./a.wasm }
  - { name: dup, path: ./a.wasm }
  - { name: dup, path: ./b.wasm }
  - { name: neg, path: ./c.wasm, timeout_ms: -1, memory_limit_mib: 999, pool_size: 99 }
  - { name: huge, path: ./d.wasm, timeout_ms: 20000 }
providers:
  - { name: x, adapter: openai, base_url: "https://api.x.com/v1", keys: [{ env: K1 }], weight: 10 }
model_routes:
  alias-x:
    - { provider: x, model: upstream-x, priority: 0 }
`))
	if err == nil {
		t.Fatal("非法插件配置必须拒绝")
	}
	for _, want := range []string{
		"plugins[0] 缺 name", "plugins[2] name \"dup\" 重名", "plugins[3](neg) timeout_ms 不可为负",
		"plugins[3](neg) memory_limit_mib", "plugins[3](neg) pool_size", "plugins[4](huge) timeout_ms(20000) 超过硬顶",
	} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("校验错误应一次列全(缺 %q): %v", want, err)
		}
	}
}

// loadOK 加载合法配置的测试助手，失败即 Fatal。
func loadOK(t *testing.T, y string) *Config {
	t.Helper()
	cfg, err := Load(writeTemp(t, y))
	if err != nil {
		t.Fatalf("配置应合法: %v", err)
	}
	return cfg
}

// TestLoad_拓扑数值域守门：weight/priority 超出数据面 int 域(MaxTopologyInt)必须在
// YAML 入口拒绝，超域巨值进 failover 加权累加会溢出为负，加权随机失效。
func TestLoad_拓扑数值域守门(t *testing.T) {
	p := writeTemp(t, `
providers:
  - name: a
    adapter: openai
    base_url: "https://api.a.com/v1"
    keys:
      - env: K1
        weight: 2147483648
    weight: 2147483649
    priority: 0
model_routes:
  m1:
    - { provider: a, model: m, priority: 0, weight: 2147483648 }
`)
	_, err := Load(p)
	if err == nil {
		t.Fatal("超 int 域的 weight/priority 必须被拒")
	}
	for _, want := range []string{
		"keys[0] weight 超出数值域",
		"weight 必须 >0 且 ≤2147483647",
		"candidates[0] weight 超出数值域",
	} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("错误信息缺 %q: %v", want, err)
		}
	}
}

// TestLoad_适配器值域单源：合法取值必须来自 adapter.Types()，config 不得手抄适配器清单。
// 无实现的形态如 cohere，文档中出现但 For 无构造分支，须在加载期即拒而非拖到装配期。
func TestLoad_适配器值域单源(t *testing.T) {
	wantDomain := strings.Join(adapter.Types(), "|")

	p := writeTemp(t, `
providers:
  - name: g
    adapter: cohere
    base_url: "https://api.cohere.com/compatibility/v1"
    keys:
      - env: COHERE_API_KEY
    weight: 10
`)
	_, err := Load(p)
	if err == nil {
		t.Fatal(`adapter: cohere 无 For 实现,必须在配置加载期被拒`)
	}
	msg := err.Error()
	if !strings.Contains(msg, "providers[0](g)") {
		t.Fatalf("错误必须定位到具体条目: %v", err)
	}
	if !strings.Contains(msg, `允许 `+wantDomain) {
		t.Fatalf("错误提示列举的值域必须与 adapter.Types() 一致(应为 %q): %v", wantDomain, msg)
	}
}

// TestLoad_native_responses声明：openai 系声明生效；anthropic 适配器声明即配置错误，
// 其直通由适配器类型本身声明。
func TestLoad_native_responses声明(t *testing.T) {
	p := writeTemp(t, `
providers:
  - name: a
    adapter: openai
    weight: 1
    native_responses: true
    base_url: "https://api.a.com/v1"
    keys:
      - env: K1
model_routes:
  alias-a:
    - { provider: a, model: upstream-a, priority: 0 }
`)
	cfg, err := Load(p)
	if err != nil {
		t.Fatalf("openai 系声明应通过: %v", err)
	}
	if !cfg.Providers[0].NativeResponses {
		t.Fatal("声明应入 schema")
	}

	p2 := writeTemp(t, `
providers:
  - name: b
    adapter: anthropic
    weight: 1
    native_responses: true
    base_url: "https://api.b.com/v1"
    keys:
      - env: K2
model_routes:
  alias-b:
    - { provider: b, model: upstream-b, priority: 0 }
`)
	_, err = Load(p2)
	if err == nil || !strings.Contains(err.Error(), "native_responses") {
		t.Fatalf("anthropic 声明应拒绝: %v", err)
	}

	// gemini 桥接翻译型无原生直通 lane，同样拒绝：静默 no-op 会伪装成已生效
	p3 := writeTemp(t, `
providers:
  - name: g
    adapter: gemini
    weight: 1
    native_responses: true
    base_url: "https://generativelanguage.googleapis.com/v1beta"
    keys:
      - env: K3
model_routes:
  alias-g:
    - { provider: g, model: gemini-x, priority: 0 }
`)
	_, err = Load(p3)
	if err == nil || !strings.Contains(err.Error(), "native_responses") {
		t.Fatalf("gemini 声明应拒绝: %v", err)
	}
}

func TestLoad_nativeMultimodalEmbeddingURL声明(t *testing.T) {
	valid := writeTemp(t, `
providers:
  - name: dashscope
    adapter: qwen
    base_url: "https://dashscope.aliyuncs.com/compatible-mode/v1"
    native_multimodal_embeddings_url: "https://dashscope.aliyuncs.com/api/v1/services/embeddings/multimodal-embedding/multimodal-embedding"
    keys:
      - env: DASHSCOPE_API_KEY
    weight: 1
model_routes:
  qwen3-vl-embedding:
    - { provider: dashscope, model: qwen3-vl-embedding, priority: 0 }
`)
	cfg, err := Load(valid)
	if err != nil {
		t.Fatalf("Qwen 原生 URL 应通过: %v", err)
	}
	if got := cfg.Providers[0].NativeMultimodalEmbeddingsURL; got != "https://dashscope.aliyuncs.com/api/v1/services/embeddings/multimodal-embedding/multimodal-embedding" {
		t.Fatalf("原生 URL 未解析: %q", got)
	}

	for name, provider := range map[string]string{
		"unsupported adapter": `adapter: openai\n    native_multimodal_embeddings_url: "https://api.example.com/native"`,
		"invalid scheme":      `adapter: qwen\n    native_multimodal_embeddings_url: "ftp://api.example.com/native"`,
		"relative URL":        `adapter: qwen\n    native_multimodal_embeddings_url: "/native"`,
	} {
		t.Run(name, func(t *testing.T) {
			yaml := strings.Replace(provider, `\n`, "\n    ", 1)
			path := writeTemp(t, `
providers:
  - name: dashscope
    `+yaml+`
    base_url: "https://dashscope.aliyuncs.com/compatible-mode/v1"
    keys:
      - env: DASHSCOPE_API_KEY
    weight: 1
model_routes:
  alias:
    - { provider: dashscope, model: qwen3-vl-embedding, priority: 0 }
`)
			if _, err := Load(path); err == nil || !strings.Contains(err.Error(), "native_multimodal_embeddings_url") {
				t.Fatalf("错误声明应在配置加载期被拒: %v", err)
			}
		})
	}
}

func TestLoad_pricingVisionInput(t *testing.T) {
	path := writeTemp(t, minimalYAML("error")+`
pricing:
  alias-a:
    currency: CNY
    input: "1.00"
    vision_input: "2.50"
    output: "3.00"
`)
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := cfg.Pricing["alias-a"].VisionInput; got != "2.50" {
		t.Fatalf("YAML vision_input 未解析: %q", got)
	}
}

// TestLoad_alerts配置面：URL 形态校验与窗口非负。
func TestLoad_alerts配置面(t *testing.T) {
	write := func(alerts string) string {
		return writeTemp(t, `
providers:
  - name: a
    adapter: openai
    weight: 1
    base_url: "https://api.a.com/v1"
    keys:
      - env: K1
model_routes:
  alias-a:
    - { provider: a, model: up-a, priority: 0 }
`+alerts)
	}
	cfg, err := Load(write(`
alerts:
  webhook_url: "https://hooks.example.com/muniu"
  dedup_window_sec: 60
`))
	if err != nil || cfg.Alerts.WebhookURL != "https://hooks.example.com/muniu" || cfg.Alerts.DedupWindowSec != 60 {
		t.Fatalf("合法 alerts 应通过: %v %+v", err, cfg.Alerts)
	}
	if _, err := Load(write(`
alerts:
  webhook_url: "ftp://nope"
`)); err == nil || !strings.Contains(err.Error(), "webhook_url") {
		t.Fatalf("非 http(s) 应拒绝: %v", err)
	}
	if _, err := Load(write(`
alerts:
  webhook_url: "https://ok.example.com/x"
  dedup_window_sec: -1
`)); err == nil || !strings.Contains(err.Error(), "dedup_window_sec") {
		t.Fatalf("负窗口应拒绝: %v", err)
	}
}

func TestBalance_缺省值与manual合法声明(t *testing.T) {
	// 手工拼装:balance 顶层节 + 渠道 manual 声明
	full := `
balance: {}
providers:
  - name: a
    adapter: openai
    base_url: "https://api.a.com/v1"
    keys:
      - env: K1
    weight: 10
    balance:
      source: manual
      currency: CNY
      below: "10.00"
model_routes:
  alias-a:
    - { provider: a, model: upstream-a, priority: 0 }
`
	cfg, err := Load(writeTemp(t, full))
	if err != nil {
		t.Fatalf("合法 balance 配置应通过: %v", err)
	}
	if cfg.Balance.Enabled == nil || !*cfg.Balance.Enabled {
		t.Fatalf("enabled 缺省应为 true")
	}
	if cfg.Balance.EvalIntervalSec != 3600 || cfg.Balance.PollTimeoutSec != 10 ||
		cfg.Balance.BurnWindowDays != 7 || cfg.Balance.BurnMinDays != 2 ||
		cfg.Balance.FailureThreshold != 3 || cfg.Balance.RearmRatioMilli != 1200 {
		t.Fatalf("全局缺省值失真: %+v", cfg.Balance)
	}
	if cfg.Balance.BurnSpikeRatioMilli == nil || *cfg.Balance.BurnSpikeRatioMilli != 5000 ||
		cfg.Balance.DropRatioMilli == nil || *cfg.Balance.DropRatioMilli != 500 {
		t.Fatalf("异常消耗旋钮缺省失真: %+v", cfg.Balance)
	}
	if len(cfg.Balance.TierHours) != 5 || cfg.Balance.TierHours[0] != 720 || cfg.Balance.TierHours[4] != 24 {
		t.Fatalf("档位缺省失真: %v", cfg.Balance.TierHours)
	}
	if cfg.Providers[0].Balance == nil || cfg.Providers[0].Balance.Source != "manual" {
		t.Fatalf("渠道级声明失真: %+v", cfg.Providers[0].Balance)
	}
}

func TestBalance_校验错误一次报全(t *testing.T) {
	full := `
balance:
  rearm_ratio_milli: 900
  tier_hours: [24, 720]
providers:
  - name: a
    adapter: openai
    base_url: "https://api.a.com/v1"
    keys:
      - env: K1
    weight: 10
    balance:
      source: deepseek
      below: "abc"
  - name: b
    adapter: openai
    base_url: "https://api.b.com/v1"
    keys:
      - env: K2
    weight: 10
    balance:
      source: gemini
model_routes:
  alias-a:
    - { provider: a, model: upstream-a, priority: 0 }
`
	_, err := Load(writeTemp(t, full))
	if err == nil {
		t.Fatalf("非法配置应拒绝")
	}
	for _, frag := range []string{"rearm_ratio_milli", "tier_hours", "balance.source 非法", "below 非法", "providers[1](b)"} {
		if !strings.Contains(err.Error(), frag) {
			t.Fatalf("错误须一次性报全 %q: %v", frag, err)
		}
	}
}

func TestBalance_渠道级来源字段约束(t *testing.T) {
	cases := []struct {
		name string
		bal  string
		want string
	}{
		{"none带字段", "balance:\n      source: none\n      below: \"1.00\"", "其余字段不得声明"},
		{"bearer带币种", "balance:\n      source: deepseek\n      currency: CNY", "currency 仅 manual/billing-compat 源声明"},
		{"billing-compat币种合法", "balance:\n      source: billing-compat\n      currency: CNY", ""},
		{"billing-compat币种非法", "balance:\n      source: billing-compat\n      currency: EUR", "currency 非法"},
		{"manual缺币种", "balance:\n      source: manual", "currency 非法"},
		{"manual带凭证", "balance:\n      source: manual\n      currency: CNY\n      access_key_env: AK", "凭证字段仅云账务源"},
		{"cloud缺凭证", "balance:\n      source: aliyun-bss", "access_key_env 必填"},
		{"cloud凭证名非法", "balance:\n      source: volc-bss\n      access_key_env: 9AK\n      secret_key_env: SK", "须为环境变量名"},
	}
	// 异常消耗旋钮:显式 0=禁用是合法形态,负值拒绝
	base := `
providers:
  - name: a
    adapter: openai
    base_url: "https://api.a.com/v1"
    keys:
      - env: K1
    weight: 10
model_routes:
  alias-a:
    - { provider: a, model: upstream-a, priority: 0 }
`
	if _, lerr := Load(writeTemp(t, "balance:\n  burn_spike_ratio_milli: 0\n  drop_ratio_milli: 0\n"+base)); lerr != nil {
		t.Fatalf("旋钮显式 0=禁用应通过: %v", lerr)
	}
	_, nerr := Load(writeTemp(t, "balance:\n  burn_spike_ratio_milli: -1\n  drop_ratio_milli: -500\n"+base))
	if nerr == nil || !strings.Contains(nerr.Error(), "burn_spike_ratio_milli") || !strings.Contains(nerr.Error(), "drop_ratio_milli") {
		t.Fatalf("负旋钮应一次报全两处: %v", nerr)
	}
	for _, c := range cases {
		full := `
providers:
  - name: a
    adapter: openai
    base_url: "https://api.a.com/v1"
    keys:
      - env: K1
    weight: 10
    ` + c.bal + `
model_routes:
  alias-a:
    - { provider: a, model: upstream-a, priority: 0 }
`
		_, err := Load(writeTemp(t, full))
		if c.want == "" { // 空期望=合法声明须通过校验
			if err != nil {
				t.Fatalf("%s: 应通过校验,实际 %v", c.name, err)
			}
			continue
		}
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Fatalf("%s: 应报 %q,实际 %v", c.name, c.want, err)
		}
	}
}

func TestBalance_source_none缺省零声明(t *testing.T) {
	full := `
providers:
  - name: a
    adapter: openai
    base_url: "https://api.a.com/v1"
    keys:
      - env: K1
    weight: 10
model_routes:
  alias-a:
    - { provider: a, model: upstream-a, priority: 0 }
`
	cfg, err := Load(writeTemp(t, full))
	if err != nil {
		t.Fatalf("无 balance 声明应通过: %v", err)
	}
	if cfg.Providers[0].Balance != nil {
		t.Fatalf("未声明渠道 Balance 应为 nil")
	}
}

func TestHealth_缺省与校验(t *testing.T) {
	base := `
providers:
  - name: a
    adapter: openai
    base_url: "https://api.a.com/v1"
    keys:
      - env: K1
    weight: 10
model_routes:
  alias-a:
    - { provider: a, model: upstream-a, priority: 0 }
`
	cfg, err := Load(writeTemp(t, base))
	if err != nil {
		t.Fatalf("无 health 节应通过: %v", err)
	}
	if cfg.Health.Enabled == nil || !*cfg.Health.Enabled || cfg.Health.FreeProbeEnabled == nil || !*cfg.Health.FreeProbeEnabled {
		t.Fatalf("health 开关缺省应全 true: %+v", cfg.Health)
	}
	if cfg.Health.ProbeIntervalSec != 300 || cfg.Health.ProbeTimeoutSec != 10 ||
		cfg.Health.FailureThreshold != 2 || cfg.Health.OpenSeconds != 300 ||
		cfg.Health.SwitchWindowSec != 300 || cfg.Health.SwitchRateMilli != 300 ||
		cfg.Health.SwitchMinSamples != 20 {
		t.Fatalf("health 缺省值失真: %+v", cfg.Health)
	}

	// 渠道级声明:free_probe 退订 + probe_model 声明制合法
	withCh := `
providers:
  - name: a
    adapter: openai
    base_url: "https://api.a.com/v1"
    keys:
      - env: K1
    weight: 10
    health:
      free_probe: false
      probe_model: up-a
model_routes:
  alias-a:
    - { provider: a, model: upstream-a, priority: 0 }
`
	if _, err := Load(writeTemp(t, withCh)); err != nil {
		t.Fatalf("渠道级探针声明应通过: %v", err)
	}

	// 无 key 渠道声明推理探针:校验期拒绝
	noKey := `
providers:
  - name: a
    adapter: openai
    base_url: "https://api.a.com/v1"
    weight: 10
    health:
      probe_model: up-a
model_routes:
  alias-a:
    - { provider: a, model: upstream-a, priority: 0 }
`
	_, err = Load(writeTemp(t, noKey))
	if err == nil || !strings.Contains(err.Error(), "keys 为空") {
		t.Fatalf("无 key 声明推理探针应拒绝: %v", err)
	}

	// 负值拒绝(一次报全)
	_, err = Load(writeTemp(t, "health:\n  probe_interval_sec: -1\n  switch_rate_milli: -5\n"+base))
	if err == nil || !strings.Contains(err.Error(), "probe_interval_sec") || !strings.Contains(err.Error(), "switch_rate_milli") {
		t.Fatalf("负值应一次报全: %v", err)
	}

	// Gemini 仅支持免费控制面探针;probe_model 必须显式拒绝,不得静默无效
	geminiProbe := `
providers:
  - name: g
    adapter: gemini
    base_url: "https://generativelanguage.googleapis.com/v1beta"
    keys:
      - env: G1
    weight: 10
    health:
      probe_model: gemini-pro
model_routes:
  alias-g:
    - { provider: g, model: gemini-pro, priority: 0 }
`
	_, err = Load(writeTemp(t, geminiProbe))
	if err == nil || !strings.Contains(err.Error(), "gemini") || !strings.Contains(err.Error(), "probe_model") {
		t.Fatalf("gemini 声明推理探针应拒绝: %v", err)
	}

	// 总开关关闭:合法
	_, err = Load(writeTemp(t, "health:\n  enabled: false\n"+base))
	if err != nil {
		t.Fatalf("总开关关闭应通过: %v", err)
	}
}

const outboundProxyBase = `
providers:
  - name: a
    adapter: openai
    base_url: "https://api.a.com/v1"
    keys:
      - env: K1
    weight: 1
  - name: b
    adapter: openai
    base_url: "https://api.b.com/v1"
    keys:
      - env: K1
    weight: 1
model_routes:
  alias-a:
    - { provider: a, model: m, priority: 0 }
    - { provider: b, model: m, priority: 1 }
`

func TestOutboundProxy_渠道级覆盖顶层_零声明归一为空(t *testing.T) {
	cfg, err := Load(writeTemp(t, "outbound_proxy: \"http://default-proxy:3128\"\n"+`
providers:
  - name: a
    adapter: openai
    base_url: "https://api.a.com/v1"
    proxy_url: "https://a-proxy:8080"
    keys:
      - env: K1
    weight: 1
  - name: b
    adapter: openai
    base_url: "https://api.b.com/v1"
    keys:
      - env: K1
    weight: 1
model_routes:
  alias-a:
    - { provider: a, model: m, priority: 0 }
    - { provider: b, model: m, priority: 1 }
`))
	if err != nil {
		t.Fatalf("合法声明应通过: %v", err)
	}
	pa, ok := cfg.ProviderByName("a")
	if !ok || pa.ProxyURL != "https://a-proxy:8080" {
		t.Fatalf("渠道声明应胜出顶层缺省: got %q", pa.ProxyURL)
	}
	pb, _ := cfg.ProviderByName("b")
	if pb.ProxyURL != "http://default-proxy:3128" {
		t.Fatalf("未声明渠道应回退顶层缺省: got %q", pb.ProxyURL)
	}

	// 零声明:归一为空串,出站回落环境变量(现状语义)
	zero, err := Load(writeTemp(t, outboundProxyBase))
	if err != nil {
		t.Fatalf("零声明应通过: %v", err)
	}
	for _, name := range []string{"a", "b"} {
		if p, _ := zero.ProviderByName(name); p.ProxyURL != "" {
			t.Fatalf("零声明渠道 %s 归一后应为空: got %q", name, p.ProxyURL)
		}
	}
}

func TestOutboundProxy_非法scheme加载期攒齐拒绝(t *testing.T) {
	_, err := Load(writeTemp(t, `outbound_proxy: "socks5://h:1080"
providers:
  - name: a
    adapter: openai
    base_url: "https://api.a.com/v1"
    proxy_url: "ftp://x:21"
    keys:
      - env: K1
    weight: 1
  - name: b
    adapter: openai
    base_url: "https://api.b.com/v1"
    proxy_url: "://nope"
    keys:
      - env: K1
    weight: 1
model_routes:
  alias-a:
    - { provider: a, model: m, priority: 0 }
`))
	if err == nil {
		t.Fatal("非法 scheme 必须加载期拒绝")
	}
	for _, want := range []string{"outbound_proxy", "providers[0](a)", "providers[1](b)"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("错误应一次报全含 %q: %v", want, err)
		}
	}
	if !strings.Contains(err.Error(), "http/https") {
		t.Fatalf("拒绝文案应提示支持形态: %v", err)
	}
}

func TestAuthOAuth_值域与账号引用约束(t *testing.T) {
	cases := []struct {
		name    string
		prov    string
		wantErr string
	}{
		{
			name: "oauth仅anthropic合法_全账号引用",
			prov: `
  - name: claude
    adapter: anthropic
    base_url: "https://api.anthropic.com"
    auth: oauth
    keys:
      - account: acc-1
      - account: acc-2
    weight: 10`,
			wantErr: "",
		},
		{
			name: "非法值文案含全值域",
			prov: `
  - name: claude
    adapter: anthropic
    base_url: "https://api.anthropic.com"
    auth: apikey
    keys:
      - account: acc-1
    weight: 10`,
			wantErr: "auth 非法",
		},
		{
			name: "非anthropic适配器声明oauth拒绝",
			prov: `
  - name: oa
    adapter: openai
    base_url: "https://api.a.com/v1"
    auth: oauth
    keys:
      - account: acc-1
    weight: 10`,
			wantErr: "auth 仅 anthropic 适配器支持",
		},
		{
			name: "oauth渠道混入env引用拒绝",
			prov: `
  - name: claude
    adapter: anthropic
    base_url: "https://api.anthropic.com"
    auth: oauth
    keys:
      - account: acc-1
      - env: K2
    weight: 10`,
			wantErr: "须全部为账号引用",
		},
		{
			name: "非oauth渠道声明账号引用拒绝",
			prov: `
  - name: claude
    adapter: anthropic
    base_url: "https://api.anthropic.com"
    auth: bearer
    keys:
      - account: acc-1
    weight: 10`,
			wantErr: "账号引用仅限 auth: oauth 渠道",
		},
		{
			name: "缺env与account双空拒绝",
			prov: `
  - name: claude
    adapter: anthropic
    base_url: "https://api.anthropic.com"
    auth: oauth
    keys:
      - weight: 5
    weight: 10`,
			wantErr: "缺 env 或 account 引用",
		},
	}
	for _, tc := range cases {
		y := `
oauth:
  authorize_url: "https://sso.example/authorize"
  token_url: "https://sso.example/token"
  client_id: cid
  callback_url: "http://127.0.0.1:8787/admin/v1/oauth/callback"
providers:` + tc.prov + `
model_routes:
  alias-claude:
    - { provider: claude, model: claude-sonnet-4-5, priority: 0 }
`
		_, err := Load(writeTemp(t, y))
		if tc.wantErr == "" {
			if err != nil {
				t.Fatalf("%s: 合法声明被拒: %v", tc.name, err)
			}
			continue
		}
		if err == nil {
			t.Fatalf("%s: 非法配置应拒绝", tc.name)
		}
		if !strings.Contains(err.Error(), tc.wantErr) {
			t.Fatalf("%s: 错误缺 %q: %v", tc.name, tc.wantErr, err)
		}
	}
}

func TestAuthOAuth_值域文案单源(t *testing.T) {
	// 文案与 adapter 值域单源:出现新值只改 adapter 一处,config 文案自动跟随
	y := `
providers:
  - name: claude
    adapter: anthropic
    base_url: "https://api.anthropic.com"
    auth: apikey
    keys:
      - account: acc-1
    weight: 10
model_routes:
  alias-claude:
    - { provider: claude, model: claude-sonnet-4-5, priority: 0 }
`
	_, err := Load(writeTemp(t, y))
	if err == nil {
		t.Fatal("非法 auth 应拒绝")
	}
	for _, frag := range []string{"bearer", adapter.AuthOAuth} {
		if !strings.Contains(err.Error(), frag) {
			t.Fatalf("值域文案缺 %q(单源失守): %v", frag, err)
		}
	}
}

func TestOAuthCfg_成套声明与oauth渠道前提(t *testing.T) {
	// oauth 渠道 + 缺 oauth 段:加载期拒绝(刷新/授权流的端点前提)
	y := `
providers:
  - name: claude
    adapter: anthropic
    base_url: "https://api.anthropic.com"
    auth: oauth
    keys:
      - account: acc-1
    weight: 10
model_routes:
  alias-claude:
    - { provider: claude, model: claude-sonnet-4-5, priority: 0 }
`
	_, err := Load(writeTemp(t, y))
	if err == nil || !strings.Contains(err.Error(), "oauth 段完整声明") {
		t.Fatalf("oauth 渠道缺 oauth 段应拒绝: %v", err)
	}

	// 部分声明拒绝
	y2 := `
oauth:
  token_url: "https://sso.example/token"
  client_id: cid
providers:
  - name: a
    adapter: openai
    base_url: "https://api.a.com/v1"
    keys:
      - env: K1
    weight: 10
model_routes:
  alias-a:
    - { provider: a, model: m, priority: 0 }
`
	_, err = Load(writeTemp(t, y2))
	if err == nil || !strings.Contains(err.Error(), "必须成套声明") {
		t.Fatalf("部分声明应拒绝: %v", err)
	}

	// 完整声明 + 非法 URL 拒绝
	y3 := `
oauth:
  authorize_url: "notaurl"
  token_url: "https://sso.example/token"
  client_id: cid
  callback_url: "http://127.0.0.1:8787/admin/v1/oauth/callback"
providers:
  - name: a
    adapter: openai
    base_url: "https://api.a.com/v1"
    keys:
      - env: K1
    weight: 10
model_routes:
  alias-a:
    - { provider: a, model: m, priority: 0 }
`
	_, err = Load(writeTemp(t, y3))
	if err == nil || !strings.Contains(err.Error(), "authorize_url 非法") {
		t.Fatalf("非法 authorize_url 应拒绝: %v", err)
	}

	// token_url / callback_url 同入 URL 校验(循环任一字段被摘除本行必红)
	y3b := `
oauth:
  authorize_url: "https://sso.example/authorize"
  token_url: "notaurl"
  client_id: cid
  callback_url: "http://127.0.0.1:8787/admin/v1/oauth/callback#frag"
providers:
  - name: a
    adapter: openai
    base_url: "https://api.a.com/v1"
    keys:
      - env: K1
    weight: 10
model_routes:
  alias-a:
    - { provider: a, model: m, priority: 0 }
`
	_, err = Load(writeTemp(t, y3b))
	if err == nil || !strings.Contains(err.Error(), "token_url 非法") || !strings.Contains(err.Error(), "callback_url 非法") {
		t.Fatalf("非法 token_url/callback_url 应拒绝: %v", err)
	}

	// 完整声明 + 非 oauth 渠道:合法(为后续录入账号预备)
	y4 := `
oauth:
  authorize_url: "https://sso.example/authorize"
  token_url: "https://sso.example/token"
  client_id: cid
  callback_url: "http://127.0.0.1:8787/admin/v1/oauth/callback"
providers:
  - name: a
    adapter: openai
    base_url: "https://api.a.com/v1"
    keys:
      - env: K1
    weight: 10
model_routes:
  alias-a:
    - { provider: a, model: m, priority: 0 }
`
	if _, err := Load(writeTemp(t, y4)); err != nil {
		t.Fatalf("完整 oauth 段应合法: %v", err)
	}
}

func TestAuthDeclarationViolations_重复账号引用与控制面源(t *testing.T) {
	// 渠道内重复账号引用:同 ID 两成员使凭据同步只达首个,其余冻结——加载期拒绝(评审域一 P2)
	provs := []Provider{
		{Name: "co", Adapter: "anthropic", Auth: "oauth",
			Keys: []KeyRef{{Account: "acc-1"}, {Account: "acc-1"}}},
	}
	vs := AuthDeclarationViolations(provs, OAuthCfg{
		AuthorizeURL: "https://s/authorize", TokenURL: "https://s/token",
		ClientID: "cid", CallbackURL: "http://127.0.0.1:8787/cb",
	})
	dup := false
	for _, v := range vs {
		if strings.Contains(v, "账号引用重复") {
			dup = true
		}
	}
	if !dup {
		t.Fatalf("重复账号引用应报违规: %v", vs)
	}
	// 合法形态零违规
	ok := []Provider{
		{Name: "co", Adapter: "anthropic", Auth: "oauth",
			Keys: []KeyRef{{Account: "acc-1"}, {Account: "acc-2"}}},
	}
	if vs := AuthDeclarationViolations(ok, OAuthCfg{
		AuthorizeURL: "https://s/authorize", TokenURL: "https://s/token",
		ClientID: "cid", CallbackURL: "http://127.0.0.1:8787/cb",
	}); len(vs) != 0 {
		t.Fatalf("合法形态应零违规: %v", vs)
	}
	// 跨渠道共享账号合法(拒绝仅限同渠道重复:跨渠道引用各自成池成员,同步各自可达;
	// 收紧为全拒的突变在本行必红)
	share := []Provider{
		{Name: "co-a", Adapter: "anthropic", Auth: "oauth",
			Keys: []KeyRef{{Account: "acc-1"}}},
		{Name: "co-b", Adapter: "anthropic", Auth: "oauth",
			Keys: []KeyRef{{Account: "acc-1"}}},
	}
	if vs := AuthDeclarationViolations(share, OAuthCfg{
		AuthorizeURL: "https://s/authorize", TokenURL: "https://s/token",
		ClientID: "cid", CallbackURL: "http://127.0.0.1:8787/cb",
	}); len(vs) != 0 {
		t.Fatalf("跨渠道共享账号应零违规: %v", vs)
	}
}

func TestAdminOIDC_成套声明与URL值域(t *testing.T) {
	base := `
providers:
  - name: a
    adapter: openai
    base_url: "https://api.a.com/v1"
    keys:
      - env: K1
    weight: 10
model_routes:
  alias-a:
    - { provider: a, model: m, priority: 0 }
`
	// 部分声明拒绝
	_, err := Load(writeTemp(t, base+`
admin_oidc:
  issuer: "https://sso.example"
  client_id: muniu-console
`))
	if err == nil || !strings.Contains(err.Error(), "必须成套声明") {
		t.Fatalf("admin_oidc 部分声明应拒绝: %v", err)
	}
	// 非绝对 URL 拒绝
	_, err = Load(writeTemp(t, base+`
admin_oidc:
  issuer: "sso.example"
  client_id: muniu-console
  redirect_url: "http://127.0.0.1:8787/admin/v1/auth/oidc/callback"
`))
	if err == nil || !strings.Contains(err.Error(), "admin_oidc.issuer 非法") {
		t.Fatalf("admin_oidc.issuer 非绝对 URL 应拒绝: %v", err)
	}
	// 完整且合法放行
	cfg, err := Load(writeTemp(t, base+`
admin_oidc:
  issuer: "https://sso.example"
  client_id: muniu-console
  redirect_url: "http://127.0.0.1:8787/admin/v1/auth/oidc/callback"
  post_logout_redirect_url: "http://127.0.0.1:8787/console/"
`))
	if err != nil {
		t.Fatalf("合法 admin_oidc 应放行: %v", err)
	}
	if !cfg.AdminOIDC.Complete() {
		t.Fatal("admin_oidc 应判定为完整声明")
	}
}

// TestAdminCookiesSecure_Secure由部署配置决定 覆盖反代终止 TLS 时不能依赖 r.TLS。
func TestAdminCookiesSecure_由部署配置决定(t *testing.T) {
	yes, no := true, false
	cases := []struct {
		name string
		cfg  Config
		want bool
	}{
		{"无联邦且未配置", Config{}, false},
		{"https issuer 缺省开启", Config{AdminOIDC: AdminOIDCCfg{Issuer: "https://sso.example"}}, true},
		{"http issuer 缺省关闭", Config{AdminOIDC: AdminOIDCCfg{Issuer: "http://sso.example"}}, false},
		{"显式关闭覆盖 https", Config{AdminOIDC: AdminOIDCCfg{Issuer: "https://sso.example"}, AdminCookieSecure: &no}, false},
		{"显式开启覆盖 http", Config{AdminOIDC: AdminOIDCCfg{Issuer: "http://sso.example"}, AdminCookieSecure: &yes}, true},
	}
	for _, tc := range cases {
		if got := tc.cfg.AdminCookiesSecure(); got != tc.want {
			t.Fatalf("%s: got %v want %v", tc.name, got, tc.want)
		}
	}
}

func TestHealth_HalfOpenZeroUnlimited(t *testing.T) {
	base := `
providers:
  - name: a
    adapter: openai
    base_url: "https://api.a.com/v1"
    keys: [ { env: K1 } ]
    weight: 1
model_routes:
  alias-a:
    - { provider: a, model: up-a, priority: 0 }
`
	cfg, err := Load(writeTemp(t, base+"health:\n  half_open_max_inflight: 0\n"))
	if err != nil {
		t.Fatalf("0=不限应通过: %v", err)
	}
	if cfg.Health.HalfOpenMaxInflight == nil || *cfg.Health.HalfOpenMaxInflight != 0 {
		t.Fatalf("0 应原样保留: %+v", cfg.Health.HalfOpenMaxInflight)
	}
	_, err = Load(writeTemp(t, base+"health:\n  half_open_max_inflight: -1\n"))
	if err == nil || !strings.Contains(err.Error(), "half_open_max_inflight") {
		t.Fatalf("负值应拒绝: %v", err)
	}
}

func TestQuotaStrategyViolations_值域与配对(t *testing.T) {
	// 非法 kind:值域文案与清单同源渲染,拒绝文案必须列全
	bad := []Provider{{Name: "g", Adapter: "openai", Quota: &ProviderQuota{Kind: "codex"}}}
	vs := QuotaStrategyViolations(bad)
	if len(vs) == 0 || !strings.Contains(vs[0], "quota.kind 非法") {
		t.Fatalf("非法 quota kind 应报违规: %v", vs)
	}
	for _, want := range []string{"none", "claude-oauth", "glm-plan", "minimax-plan", "mimo-plan", "opencode-go", "volc-ark"} {
		if !strings.Contains(vs[0], want) {
			t.Fatalf("值域文案缺 %s: %s", want, vs[0])
		}
	}
	// claude-oauth 配对:仅 auth: oauth 的 anthropic 渠道可声明
	bearer := []Provider{{Name: "c", Adapter: "anthropic", Auth: adapter.AuthBearer,
		Quota: &ProviderQuota{Kind: QuotaKindClaudeOAuth}}}
	vs = QuotaStrategyViolations(bearer)
	if len(vs) == 0 || !strings.Contains(strings.Join(vs, ";"), "auth: oauth") {
		t.Fatalf("bearer 渠道声明 claude-oauth 应报配对违规: %v", vs)
	}
	// bearer 系逐 key 源不得声明在 oauth 渠道
	oauthCh := []Provider{{Name: "c", Adapter: "anthropic", Auth: adapter.AuthOAuth,
		Quota: &ProviderQuota{Kind: QuotaKindGLMPlan}}}
	vs = QuotaStrategyViolations(oauthCh)
	if len(vs) == 0 || !strings.Contains(strings.Join(vs, ";"), "oauth 渠道不可声明") {
		t.Fatalf("oauth 渠道声明 bearer 系 kind 应被拒: %v", vs)
	}
	// volc-ark 账户级源须声明 Access-Key 凭据引用
	noAK := []Provider{{Name: "v", Adapter: "openai", Quota: &ProviderQuota{Kind: QuotaKindVolcArk}}}
	vs = QuotaStrategyViolations(noAK)
	if len(vs) == 0 || !strings.Contains(strings.Join(vs, ";"), "access_key_env") {
		t.Fatalf("volc-ark 缺 access_key_env 应被拒: %v", vs)
	}
	// 非法 key_strategy
	badSt := []Provider{{Name: "s", Adapter: "openai", KeyStrategy: "fastest"}}
	vs = QuotaStrategyViolations(badSt)
	if len(vs) == 0 || !strings.Contains(vs[0], "key_strategy 非法") || !strings.Contains(vs[0], "soonest_reset") {
		t.Fatalf("非法 key_strategy 应报违规并列全值域: %v", vs)
	}
	// 合法形态零违规
	ok := []Provider{
		{Name: "c", Adapter: "anthropic", Auth: adapter.AuthOAuth,
			Quota: &ProviderQuota{Kind: QuotaKindClaudeOAuth}, KeyStrategy: KeyStrategySoonestReset},
		{Name: "g", Adapter: "openai",
			Quota: &ProviderQuota{Kind: QuotaKindGLMPlan}, KeyStrategy: KeyStrategyRemaining},
		{Name: "v", Adapter: "openai",
			Quota: &ProviderQuota{Kind: QuotaKindVolcArk, AccessKeyEnv: "VOLC_AK", SecretKeyEnv: "VOLC_SK"}},
		{Name: "p", Adapter: "openai", KeyStrategy: KeyStrategySequential},
	}
	if vs = QuotaStrategyViolations(ok); len(vs) != 0 {
		t.Fatalf("合法声明应零违规: %v", vs)
	}
}

func TestLoad_quota声明非法加载期拒绝(t *testing.T) {
	_, err := Load(writeTemp(t, `
providers:
  - { name: g, adapter: openai, base_url: "https://api.g.com", keys: [{ env: K1 }], weight: 1,
      quota: { kind: codex } }
model_routes:
  a:
    - { provider: g, model: m, priority: 0 }
`))
	if err == nil || !strings.Contains(err.Error(), "quota.kind 非法") {
		t.Fatalf("YAML 源非法 quota kind 应加载期拒绝: %v", err)
	}
	// 配对错误同源拒绝:bearer anthropic 声明 claude-oauth
	_, err = Load(writeTemp(t, `
providers:
  - name: c
    adapter: anthropic
    base_url: "https://api.c.com"
    auth: bearer
    keys: [{ env: K1 }]
    weight: 1
    quota: { kind: claude-oauth }
model_routes:
  a:
    - { provider: c, model: m, priority: 0 }
`))
	if err == nil || !strings.Contains(err.Error(), "auth: oauth") {
		t.Fatalf("bearer anthropic 声明 claude-oauth 应加载期拒绝: %v", err)
	}
}

func TestLoad_metering缺省物化(t *testing.T) {
	// managed 前置：服务身份与 base_url
	mustLoad := func(meteringExtra string) (*Config, error) {
		return Load(writeTemp(t, `
control_plane:
  mode: managed
  base_url: "http://127.0.0.1:8788"
  service_token: "token-0123456789abcdef"
providers:
  - { name: a, adapter: openai, base_url: "https://api.a.com/v1", keys: [{ env: K1 }], weight: 1 }
model_routes:
  a:
    - { provider: a, model: m, priority: 0 }
metering:
`+meteringExtra))
	}
	// buffer_capacity 缺省须在 validate 期物化为 1_000_000（消费方不再各自兜底）
	cfg, err := mustLoad("")
	if err != nil {
		t.Fatalf("合法配置应通过: %v", err)
	}
	if cfg.Metering.BufferCapacity != 1_000_000 {
		t.Fatalf("buffer_capacity 缺省应物化为 1_000_000, 实得 %d", cfg.Metering.BufferCapacity)
	}
	// settlement 缺省须在 validate 期物化为 metering.DefaultSettlement（消费方不再各自兜底）
	if cfg.Metering.Settlement != metering.DefaultSettlement {
		t.Fatalf("settlement 缺省应物化为 %s, 实得 %s", metering.DefaultSettlement, cfg.Metering.Settlement)
	}
	// 显式声明时原样保留
	cfg, err = mustLoad("  buffer_capacity: 4096\n")
	if err != nil {
		t.Fatalf("显式 buffer_capacity 应通过: %v", err)
	}
	if cfg.Metering.BufferCapacity != 4096 {
		t.Fatalf("显式 buffer_capacity 应原样保留, 实得 %d", cfg.Metering.BufferCapacity)
	}
	// settlement 小写在 validate 期归一为大写（main.go 直读,装配层不再 ToUpper）
	cfg, err = mustLoad("  settlement: usd\n")
	if err != nil {
		t.Fatalf("小写 settlement 应通过: %v", err)
	}
	if cfg.Metering.Settlement != "USD" {
		t.Fatalf("settlement 应大写归一为 USD, 实得 %s", cfg.Metering.Settlement)
	}
	// 物化后缺省值仍须满足 ≥ flush_batch 约束
	_, err = mustLoad("  flush_batch: 2_000_000\n")
	if err == nil || !strings.Contains(err.Error(), "不可小于 flush_batch") {
		t.Fatalf("buffer_capacity 物化后仍应受 ≥ flush_batch 约束: %v", err)
	}
}
