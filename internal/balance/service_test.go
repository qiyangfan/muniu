package balance

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"modernc.org/sqlite"

	"github.com/solvela/muniu/internal/alerting"
	"github.com/solvela/muniu/internal/store"
)

// hookCapture webhook 收端:原子收集载荷,轮询断言用。
type hookCapture struct {
	mu      sync.Mutex
	payload []map[string]any
}

func (h *hookCapture) add(v map[string]any) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.payload = append(h.payload, v)
}

func (h *hookCapture) all() []map[string]any {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := make([]map[string]any, len(h.payload))
	copy(out, h.payload)
	return out
}

func (h *hookCapture) eventsOf(prefix string) []map[string]any {
	var out []map[string]any
	for _, p := range h.all() {
		if ev, _ := p["event"].(string); strings.HasPrefix(ev, prefix) {
			out = append(out, p)
		}
	}
	return out
}

// waitFor 轮询至条件成立或超时,超时即 Fatal。
func waitFor(t *testing.T, desc string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("等待超时: %s", desc)
}

type testEnv struct {
	db     *sql.DB
	svc    *Service
	hooks  *hookCapture
	bindMu sync.Mutex
	bind   map[string]ChannelBinding
	stub   *httptest.Server
	script *stubScript
}

// addBinding 声明渠道绑定:循环 goroutine 会经 Sources 读本表,直写必须持锁。
func (e *testEnv) addBinding(name string, b ChannelBinding) {
	e.bindMu.Lock()
	defer e.bindMu.Unlock()
	e.bind[name] = b
}

// stubScript 可翻面的假上游剧本:响应由互斥锁保护,race 下换剧本无数据竞争。
type stubScript struct {
	mu     sync.Mutex
	status int
	body   string
}

func (s *stubScript) handle(w http.ResponseWriter, _ *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(s.status)
	_, _ = w.Write([]byte(s.body))
}

func (s *stubScript) flip(status int, body string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.status, s.body = status, body
}

// newTestEnv 组装真库 + 假上游 + webhook 收端;stubBody 为空时不建 stub(纯 manual 场景)。
func newTestEnv(t *testing.T, stubStatus int, stubBody string, mutate func(*Options)) *testEnv {
	t.Helper()
	db, err := store.Open(context.Background(), filepath.Join(t.TempDir(), "svc.db"))
	if err != nil {
		t.Fatalf("开库: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	env := &testEnv{
		db:    db,
		hooks: &hookCapture{},
		bind:  map[string]ChannelBinding{},
	}
	if stubBody != "" || stubStatus != 0 {
		env.script = &stubScript{status: stubStatus, body: stubBody}
		env.stub = httptest.NewServer(http.HandlerFunc(env.script.handle))
		t.Cleanup(env.stub.Close)
	}
	hooksSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var p map[string]any
		_ = json.NewDecoder(r.Body).Decode(&p)
		env.hooks.add(p)
		w.WriteHeader(200)
	}))
	t.Cleanup(hooksSrv.Close)

	opts := Options{
		DB:          db,
		Notifier:    alerting.New(alerting.Options{WebhookURL: hooksSrv.URL, Logger: testLogger(t)}),
		Logger:      testLogger(t),
		Interval:    40 * time.Millisecond,
		PollTimeout: time.Second,
		Settlement:  "CNY",
		Now:         func() time.Time { return time.Now() },
		Sources: func() map[string]ChannelBinding {
			env.bindMu.Lock()
			defer env.bindMu.Unlock()
			out := map[string]ChannelBinding{}
			for k, v := range env.bind {
				out[k] = v
			}
			return out
		},
	}
	if mutate != nil {
		mutate(&opts)
	}
	env.svc = NewService(context.Background(), opts)
	t.Cleanup(env.svc.Close)
	return env
}

func (e *testEnv) start() { e.svc.Start() }

// seedUsage 插入某渠道窗口内的消耗行(分布在不同自然日,保证最小样本)。
func seedUsage(t *testing.T, env *testEnv, provider string, days int, perDay int64) {
	t.Helper()
	now := time.Now()
	rows := make([]store.UsageRow, 0, days)
	for i := 0; i < days; i++ {
		rows = append(rows, store.UsageRow{
			ID: uuidLike(provider, i), RequestID: "r", TenantID: "t", APIKeyID: "k",
			Provider: provider, ModelAlias: "m", UpstreamModel: "m",
			Status: "ok", CostCredits: perDay, Currency: "CNY",
			CreatedAt: now.AddDate(0, 0, -i).Truncate(time.Hour),
		})
	}
	if err := store.InsertUsageBatch(context.Background(), env.db, rows); err != nil {
		t.Fatalf("种子消耗行: %v", err)
	}
}

func uuidLike(p string, i int) string {
	return p + "-usage-" + time.Now().Format("20060102150405") + "-" + itoa(i)
}

func itoa(i int) string {
	if i == 0 {
		return "0"
	}
	digits := ""
	for ; i > 0; i /= 10 {
		digits = string(rune('0'+i%10)) + digits
	}
	return digits
}

// testLogger 静默日志(io.Discard),测试输出零噪音。
func testLogger(t *testing.T) *slog.Logger {
	t.Helper()
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

// mustQuerier 构造指向 stub 的 Bearer 查询器。
func mustQuerier(t *testing.T, kind, baseURL string) Querier {
	t.Helper()
	q, err := For(kind, SourceConfig{BaseURL: baseURL})
	if err != nil || q == nil {
		t.Fatalf("构造查询器 %s: %v", kind, err)
	}
	return q
}

func TestLoop_Bearer启动即评与快照落库(t *testing.T) {
	env := newTestEnv(t, 200, `{"is_available":true,"balance_infos":[{"currency":"CNY","total_balance":"110.00"}]}`, nil)
	env.addBinding("deepseek", ChannelBinding{
		Kind:    SourceDeepseek,
		Querier: mustQuerier(t, SourceDeepseek, env.stub.URL),
		Keys:    []ChannelKey{{ID: "DSK", Value: "sk-x"}},
	})
	env.start()
	waitFor(t, "快照落库", func() bool {
		rows, err := store.ListBalanceSnapshots(context.Background(), env.db, "deepseek")
		return err == nil && len(rows) == 1 && rows[0].BalanceCredits != nil && *rows[0].BalanceCredits == 110_000_000_000
	})
	rows, _ := store.ListBalanceSnapshots(context.Background(), env.db, "deepseek")
	if rows[0].Currency != "CNY" || rows[0].Source != SourceDeepseek || rows[0].ConsecutiveFailures != 0 {
		t.Fatalf("快照字段失真: %+v", rows[0])
	}
}

func TestLoop_manual档位告警发射与载荷上下文(t *testing.T) {
	env := newTestEnv(t, 0, "", nil)
	env.addBinding("ch", ChannelBinding{Kind: SourceManual, Currency: "CNY"})
	// 余额 30,日耗 10 → 剩余 72h:168/72 档触发,24 档不触发
	seedUsage(t, env, "ch", 7, 10_000_000_000)
	env.start()
	// 启动即评先跑一轮(此时无快照);手动录入触发 refresh
	waitFor(t, "首轮评估落位", func() bool { time.Sleep(50 * time.Millisecond); return true })
	if err := env.svc.RecordManual(context.Background(), "ch", "30", "CNY"); err != nil {
		t.Fatalf("手动录入: %v", err)
	}
	waitFor(t, "档位告警发射", func() bool {
		return len(env.hooks.eventsOf("balance_tier:ch:168h")) >= 1 &&
			len(env.hooks.eventsOf("balance_tier:ch:72h")) >= 1
	})
	if len(env.hooks.eventsOf("balance_tier:ch:24h")) != 0 {
		t.Fatalf("24h 档不应触发: %+v", env.hooks.eventsOf("balance_tier:ch:24h"))
	}
	evt := env.hooks.eventsOf("balance_tier:ch:72h")[0]
	if evt["severity"] != "warning" {
		t.Fatalf("72h 档严重级失真: %+v", evt)
	}
	ctxMap, _ := evt["context"].(map[string]any)
	if ctxMap == nil || ctxMap["provider"] != "ch" || ctxMap["balance"] != "30" {
		t.Fatalf("载荷上下文失真: %+v", evt)
	}
	// 状态持久:firing 态在库
	states, _ := store.ListAlertStates(context.Background(), env.db, "ch")
	firingCount := 0
	for _, st := range states {
		if st.Firing {
			firingCount++
		}
	}
	if firingCount != 4 {
		t.Fatalf("持久化 firing 态失真: %+v", states)
	}
}

func TestLoop_失败容忍单次运维告警与成功解除(t *testing.T) {
	env := newTestEnv(t, 500, `{}`, func(o *Options) { o.FailureThreshold = 2 })
	env.addBinding("volc", ChannelBinding{
		Kind:    SourceVolcBSS,
		Querier: &volcBSSQuerier{accessKey: "ak", secretKey: "sk", endpoint: env.stub.URL},
		Keys:    []ChannelKey{{ID: store.AccountKeyID}},
	})
	env.start()
	waitFor(t, "运维告警单次发射", func() bool {
		return len(env.hooks.eventsOf("balance_source_error:volc")) == 1
	})
	// 继续失败:不重复发射
	time.Sleep(120 * time.Millisecond)
	if n := len(env.hooks.eventsOf("balance_source_error:volc")); n != 1 {
		t.Fatalf("连续失败不得重复发射,实际 %d 次", n)
	}
	states, _ := store.ListAlertStates(context.Background(), env.db, "volc")
	var seFiring bool
	for _, st := range states {
		if st.RuleKey == ruleKeySourceError && st.Firing {
			seFiring = true
		}
	}
	if !seFiring {
		t.Fatalf("source_error 状态应 firing: %+v", states)
	}
	// 上游恢复:计数清零并解除
	env.script.flip(200, `{"Result":{"BalanceList":[{"Balance":"8.00","Currency":"CNY"}]}}`)
	waitFor(t, "恢复后解除", func() bool {
		states, _ := store.ListAlertStates(context.Background(), env.db, "volc")
		for _, st := range states {
			if st.RuleKey == ruleKeySourceError {
				// 解除后 last_fired_at 必须保留(运维可追溯上次触发)
				if st.Firing || st.LastFiredAt == nil {
					return false
				}
			}
		}
		rows, _ := store.ListBalanceSnapshots(context.Background(), env.db, "volc")
		return len(rows) == 1 && rows[0].ConsecutiveFailures == 0 && rows[0].BalanceCredits != nil
	})
}

func TestClose_优雅停止(t *testing.T) {
	env := newTestEnv(t, 0, "", nil)
	env.addBinding("ch", ChannelBinding{Kind: SourceManual, Currency: "CNY"})
	env.start()
	done := make(chan struct{})
	go func() { env.svc.Close(); close(done) }()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatalf("Close 未在预算内返回")
	}
}

func TestService_Start幂等(t *testing.T) {
	svc := NewService(context.Background(), Options{Interval: time.Hour})
	svc.Start()
	svc.Start()
	svc.Close()
}

func TestService_启动前关闭立即返回(t *testing.T) {
	svc := NewService(context.Background(), Options{PollTimeout: time.Nanosecond})
	done := make(chan struct{})
	go func() {
		svc.Close()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(100 * time.Millisecond):
		t.Fatal("未启动的余额服务关闭时不应等待超时")
	}
}

func TestRecordManual_校验路径(t *testing.T) {
	env := newTestEnv(t, 0, "", nil)
	env.addBinding("ch", ChannelBinding{Kind: SourceManual, Currency: "CNY"})
	env.addBinding("ds", ChannelBinding{Kind: SourceDeepseek})
	if err := env.svc.RecordManual(context.Background(), "ch", "abc", "CNY"); err == nil {
		t.Fatalf("非法金额应拒绝")
	}
	if err := env.svc.RecordManual(context.Background(), "ch", "10", "USD"); err == nil {
		t.Fatalf("币种不一致应拒绝")
	}
	if err := env.svc.RecordManual(context.Background(), "ds", "10", "CNY"); err == nil {
		t.Fatalf("非 manual 渠道应拒绝")
	}
	if err := env.svc.RecordManual(context.Background(), "ch", "-1", "CNY"); err == nil {
		t.Fatalf("负金额应拒绝")
	}
	if err := env.svc.RecordManual(context.Background(), "ch", "0", "CNY"); err == nil {
		t.Fatalf("零金额应拒绝(主规格:非正数 400)")
	}
	if err := env.svc.RecordManual(context.Background(), "ch", "12.34", "cny"); err != nil {
		t.Fatalf("小写币种应归一接受: %v", err)
	}
	rows, _ := store.ListBalanceSnapshots(context.Background(), env.db, "ch")
	if len(rows) != 1 || rows[0].BalanceCredits == nil || *rows[0].BalanceCredits != 12_340_000_000 {
		t.Fatalf("录入快照失真: %+v", rows)
	}
	if rows[0].Currency != "CNY" || rows[0].ManualAmount != "12.34" || rows[0].KeyID != store.AccountKeyID {
		t.Fatalf("录入字段失真: %+v", rows[0])
	}
}

func TestOverview_字段形态与降级文案(t *testing.T) {
	env := newTestEnv(t, 0, "", nil)
	env.addBinding("ch", ChannelBinding{Kind: SourceManual, Currency: "CNY", BelowCredits: ptrInt(5_000_000_000)})
	seedUsage(t, env, "ch", 7, 10_000_000_000)
	env.start()
	_ = env.svc.RecordManual(context.Background(), "ch", "30", "CNY")
	// 等待条件与下方断言同口径(firing 计数达标):告警状态逐规则独立落库无事务,
	// 等「表非空」会读到写了一半的中间态(CI shuffle 下踩中过)。
	waitFor(t, "评估完成", func() bool {
		for _, p := range env.svc.Overview(context.Background()) {
			if p.Provider != "ch" {
				continue
			}
			firing := 0
			for _, a := range p.Alerts {
				if a.Firing {
					firing++
				}
			}
			return firing == 4
		}
		return false
	})
	ov := env.svc.Overview(context.Background())
	if len(ov) != 1 {
		t.Fatalf("总览渠道数失真: %+v", ov)
	}
	p := ov[0]
	if p.Provider != "ch" || p.Source != SourceManual || p.Below != "5" {
		t.Fatalf("总览基础字段失真: %+v", p)
	}
	if p.MinEffective == nil || *p.MinEffective != "30" {
		t.Fatalf("有效余额失真: %+v", p.MinEffective)
	}
	if p.BurnPerDayCredits != 10_000_000_000 || p.DaysWithUsage != 7 {
		t.Fatalf("燃速字段失真: %+v", p)
	}
	if p.RemainingHours == nil || *p.RemainingHours != 72 {
		t.Fatalf("剩余小时失真: %+v", p)
	}
	if len(p.Keys) != 1 || p.Keys[0].Balance == nil || *p.Keys[0].Balance != "30" || p.Keys[0].Snapshot == nil {
		t.Fatalf("key 视图失真: %+v", p.Keys)
	}
	firingRules := 0
	for _, a := range p.Alerts {
		if a.Firing {
			firingRules++
		}
	}
	if firingRules != 4 {
		t.Fatalf("告警态视图失真: %+v", p.Alerts)
	}
	// 降级文案原因通道:零消耗渠道
	_ = env.svc.RecordManual(context.Background(), "empty", "3", "CNY")
	env.addBinding("empty", ChannelBinding{Kind: SourceManual, Currency: "CNY"})
	env.svc.RequestRefresh("empty")
	waitFor(t, "empty 渠道评估", func() bool {
		for _, p := range env.svc.Overview(context.Background()) {
			if p.Provider == "empty" {
				return p.EstimateReason == ReasonNoUsage
			}
		}
		return false
	})
}

func TestRecordManual_未声明渠道拒绝(t *testing.T) {
	env := newTestEnv(t, 0, "", nil)
	env.bind["ch"] = ChannelBinding{Kind: SourceManual, Currency: "CNY"}
	if err := env.svc.RecordManual(context.Background(), "ghost", "12.34", "CNY"); err == nil {
		t.Fatalf("未声明渠道应拒绝录入")
	}
	rows, _ := store.ListBalanceSnapshots(context.Background(), env.db, "ghost")
	if len(rows) != 0 {
		t.Fatalf("未声明渠道不得落库: %+v", rows)
	}
}

func TestLoop_移除key后残留快照被清理(t *testing.T) {
	env := newTestEnv(t, 200, `{"is_available":true,"balance_infos":[{"currency":"CNY","total_balance":"110.00"}]}`, nil)
	env.addBinding("dsx", ChannelBinding{
		Kind:    SourceDeepseek,
		Querier: mustQuerier(t, SourceDeepseek, env.stub.URL),
		Keys:    []ChannelKey{{ID: "K1", Value: "sk-a"}}, // K2 已被拓扑移除
	})
	now := time.Now()
	// 预置 K1/K2 两行残留快照(K2 为幽灵)
	c1, c2 := int64(10), int64(500)
	_ = store.RecordBalanceSuccess(context.Background(), env.db, store.BalanceSnapshot{
		Provider: "dsx", KeyID: "K1", Source: SourceDeepseek, BalanceCredits: &c1, Currency: "CNY", AsOfAt: now, UpdatedAt: now,
	})
	_ = store.RecordBalanceSuccess(context.Background(), env.db, store.BalanceSnapshot{
		Provider: "dsx", KeyID: "K2", Source: SourceDeepseek, BalanceCredits: &c2, Currency: "CNY", AsOfAt: now, UpdatedAt: now,
	})
	env.start()
	waitFor(t, "残留行清理且 K1 刷新", func() bool {
		rows, err := store.ListBalanceSnapshots(context.Background(), env.db, "dsx")
		if err != nil || len(rows) != 1 {
			return false
		}
		return rows[0].KeyID == "K1" && rows[0].BalanceCredits != nil && *rows[0].BalanceCredits == 110_000_000_000
	})
}

func TestLoop_失败占位行总览零值时刻守卫(t *testing.T) {
	env := newTestEnv(t, 500, `{}`, func(o *Options) { o.FailureThreshold = 99 })
	env.bind["volc"] = ChannelBinding{
		Kind:    SourceVolcBSS,
		Querier: &volcBSSQuerier{accessKey: "ak", secretKey: "sk", endpoint: env.stub.URL},
		Keys:    []ChannelKey{{ID: store.AccountKeyID}},
	}
	env.start()
	waitFor(t, "失败占位行落库", func() bool {
		rows, err := store.ListBalanceSnapshots(context.Background(), env.db, "volc")
		return err == nil && len(rows) == 1 && rows[0].BalanceCredits == nil
	})
	for _, p := range env.svc.Overview(context.Background()) {
		if p.Provider != "volc" {
			continue
		}
		if len(p.Keys) != 1 {
			t.Fatalf("key 视图缺失: %+v", p)
		}
		if p.Keys[0].AsOfAt != "" {
			t.Fatalf("失败占位行不得透出零值时刻: %q", p.Keys[0].AsOfAt)
		}
		if p.Keys[0].Balance != nil {
			t.Fatalf("占位行余额应为 null: %+v", p.Keys[0])
		}
		return
	}
	t.Fatalf("总览缺 volc 渠道")
}

// TestLoop_逐key余额回写回调 Bearer 族逐 key 评估必须触发回写回调:
// 有效余额=0 → exhausted=true;充值后 >0 → false;查询失败零回调(余额源故障不驱动冷却迁移)。
func TestLoop_逐key余额回写回调(t *testing.T) {
	var mu sync.Mutex
	var calls []string
	env := newTestEnv(t, 200, `{"is_available":true,"balance_infos":[{"currency":"CNY","total_balance":"0.00"}]}`,
		func(o *Options) {
			o.OnKeyEvaluated = func(provider, keyID string, exhausted bool, _ time.Time) {
				mu.Lock()
				defer mu.Unlock()
				calls = append(calls, provider+"/"+keyID+"/"+fmtBool(exhausted))
			}
		})
	env.addBinding("ds", ChannelBinding{
		Kind:    SourceDeepseek,
		Querier: mustQuerier(t, SourceDeepseek, env.stub.URL),
		Keys:    []ChannelKey{{ID: "D1", Value: "sk-1"}, {ID: "D2", Value: "sk-2"}},
	})
	env.start()
	waitFor(t, "两 key 欠费回调", func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(calls) == 2
	})

	// 查询失败:零回调
	mu.Lock()
	calls = nil
	mu.Unlock()
	env.script.flip(500, "{}")
	waitFor(t, "失败轮发生(连续失败阈值告警)", func() bool {
		return len(env.hooks.eventsOf("balance_source_error:ds")) >= 1
	})
	mu.Lock()
	n := len(calls)
	mu.Unlock()
	if n != 0 {
		t.Fatalf("查询失败轮不得回调: %v", calls)
	}

	// 充值:>0 → false
	mu.Lock()
	calls = nil
	mu.Unlock()
	env.script.flip(200, `{"is_available":true,"balance_infos":[{"currency":"CNY","total_balance":"2.28"}]}`)
	waitFor(t, "充值回调", func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(calls) == 2
	})
	mu.Lock()
	defer mu.Unlock()
	for _, c := range calls {
		if !strings.HasSuffix(c, "/false") {
			t.Fatalf("充值后应回调 false: %v", calls)
		}
	}
}

func fmtBool(b bool) string {
	if b {
		return "true"
	}
	return "false"
}

// TestLoop_回写回调_负余额与不可知边界 评审 B1 哨兵:负余额(透支)必须回调 exhausted=true
// (仅 >0 才释放);余额不可知(limit=null)零回调——两类形态此前会把 402 证据建立的欠费
// 冷却周期性抹掉,阶梯清零永不推进。
func TestLoop_回写回调_负余额与不可知边界(t *testing.T) {
	var mu sync.Mutex
	var seen []bool
	env := newTestEnv(t, 200, `{"is_available":true,"balance_infos":[{"currency":"CNY","total_balance":"-1.50"}]}`,
		func(o *Options) {
			o.OnKeyEvaluated = func(_, _ string, exhausted bool, _ time.Time) {
				mu.Lock()
				defer mu.Unlock()
				seen = append(seen, exhausted)
			}
		})
	env.addBinding("ds", ChannelBinding{
		Kind:    SourceDeepseek,
		Querier: mustQuerier(t, SourceDeepseek, env.stub.URL),
		Keys:    []ChannelKey{{ID: "D1", Value: "sk-1"}},
	})
	env.start()
	waitFor(t, "负余额回调", func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(seen) >= 1
	})
	if !seen[0] {
		t.Fatalf("负余额(透支)应回调 exhausted=true: %v", seen)
	}

	// 不可知(credits=nil)零回调:openrouter limit=null 形态经 SourceOpenrouter 驱动
	mu.Lock()
	seen = seen[:0]
	mu.Unlock()
	env2 := newTestEnv(t, 200, `{"data":{"limit":null,"usage":0}}`, func(o *Options) {
		o.OnKeyEvaluated = func(_, _ string, _ bool, _ time.Time) {
			t.Error("不可知形态不得回调")
		}
	})
	env2.addBinding("or", ChannelBinding{
		Kind:    SourceOpenrouter,
		Querier: mustQuerier(t, SourceOpenrouter, env2.stub.URL),
		Keys:    []ChannelKey{{ID: "O1", Value: "sk-o"}},
	})
	env2.start()
	time.Sleep(120 * time.Millisecond) // 数个评估周期,零回调即断言成立
}

func TestObserve_逐key衰减按归因消耗(t *testing.T) {
	// ADR-0029 根修:双 key 渠道各自按归因消耗衰减,不再双计渠道全域消耗;
	// NULL 归因行(迁移前旧行)与估算行不参与衰减
	env := newTestEnv(t, 0, "", nil)
	now := time.Now().UTC()
	asOf := now.Add(-time.Hour)
	k1, k2 := int64(100_000_000_000), int64(200_000_000_000)
	for _, snap := range []store.BalanceSnapshot{
		{Provider: "ch", KeyID: "k1", Source: "manual", BalanceCredits: &k1, Currency: "CNY", AsOfAt: asOf, UpdatedAt: asOf},
		{Provider: "ch", KeyID: "k2", Source: "manual", BalanceCredits: &k2, Currency: "CNY", AsOfAt: asOf, UpdatedAt: asOf},
	} {
		if err := store.RecordBalanceSuccess(context.Background(), env.db, snap); err != nil {
			t.Fatalf("种快照: %v", err)
		}
	}
	rows := []store.UsageRow{
		{ID: "u-k1", RequestID: "r", Provider: "ch", UpstreamModel: "m", UpstreamKeyID: "k1",
			Status: "ok", CostCredits: 10, Currency: "CNY", CreatedAt: now.Add(-30 * time.Minute)},
		{ID: "u-k2", RequestID: "r", Provider: "ch", UpstreamModel: "m", UpstreamKeyID: "k2",
			Status: "ok", CostCredits: 50, Currency: "CNY", CreatedAt: now.Add(-30 * time.Minute)},
		{ID: "u-k2est", RequestID: "r", Provider: "ch", UpstreamModel: "m", UpstreamKeyID: "k2",
			Status: "ok", CostCredits: 999, Currency: "CNY", Estimated: true, CreatedAt: now.Add(-30 * time.Minute)},
		{ID: "u-old", RequestID: "r", Provider: "ch", UpstreamModel: "m",
			Status: "ok", CostCredits: 777, Currency: "CNY", CreatedAt: now.Add(-30 * time.Minute)},
	}
	if err := store.InsertUsageBatch(context.Background(), env.db, rows); err != nil {
		t.Fatalf("种消耗行: %v", err)
	}
	snapRows, err := store.ListBalanceSnapshots(context.Background(), env.db, "ch")
	if err != nil {
		t.Fatalf("读快照: %v", err)
	}
	_, keys := env.svc.observe(context.Background(), "ch", snapRows, now)
	byKey := map[string]KeyBalance{}
	for _, kb := range keys {
		byKey[kb.KeyID] = kb
	}
	if byKey["k1"].SpendCredits != 10 {
		t.Fatalf("k1 应只衰减自身归因消耗 10: %+v", byKey["k1"])
	}
	if byKey["k2"].SpendCredits != 50 {
		t.Fatalf("k2 应只衰减自身归因消耗 50(估算行排除): %+v", byKey["k2"])
	}
}

// ---- M17 读放大守卫:driver 层最小计数桩 ----

// snapshotCountDriver 包装真 sqlite 驱动,统计 SELECT provider_balances 的查询次数;
// store 函数为包级直连(无接口缝),计数只能在 database/sql 驱动层拦截。
var (
	countOnce     sync.Once
	snapshotReads atomic.Int64
)

// snapshotCountDriver 驱动包装;Open 逐连接包一层 conn。
type snapshotCountDriver struct{ inner driver.Driver }

func (d *snapshotCountDriver) Open(name string) (driver.Conn, error) {
	inner, err := d.inner.Open(name)
	if err != nil {
		return nil, err
	}
	return &snapshotCountConn{inner: inner}, nil
}

func isSnapshotSelect(q string) bool {
	low := strings.ToLower(strings.TrimSpace(q))
	return strings.HasPrefix(low, "select") && strings.Contains(low, "from provider_balances")
}

// snapshotCountConn 拦截 Query 路径计数;database/sql 对 QueryContext 优先走
// QueryerContext,兜底 Prepare 路径(包装 stmt)同样计数,两条路径不重不漏。
type snapshotCountConn struct{ inner driver.Conn }

func (c *snapshotCountConn) Prepare(q string) (driver.Stmt, error) {
	st, err := c.inner.Prepare(q)
	if err != nil {
		return nil, err
	}
	return &snapshotCountStmt{inner: st, q: q}, nil
}

func (c *snapshotCountConn) Close() error { return c.inner.Close() }

// Begin 是 driver.Conn 契约必需方法;inner 转发保留旧接口兜底,modernc 实际走 ConnBeginTx。
func (c *snapshotCountConn) Begin() (driver.Tx, error) {
	return c.inner.Begin() //nolint:staticcheck // 兜底转发,见上注释
}

func (c *snapshotCountConn) QueryContext(ctx context.Context, q string,
	args []driver.NamedValue) (driver.Rows, error) {
	if isSnapshotSelect(q) {
		snapshotReads.Add(1)
	}
	if qe, ok := c.inner.(driver.QueryerContext); ok {
		return qe.QueryContext(ctx, q, args)
	}
	st, err := c.inner.Prepare(q)
	if err != nil {
		return nil, err
	}
	defer func() { _ = st.Close() }()
	vals := make([]driver.Value, len(args))
	for i, a := range args {
		vals[i] = a.Value
	}
	return st.Query(vals) //nolint:staticcheck // Prepare 兜底路径的旧接口转发,见 snapshotCountConn 注释
}

type snapshotCountStmt struct {
	inner driver.Stmt
	q     string
}

func (s *snapshotCountStmt) Close() error { return s.inner.Close() }

func (s *snapshotCountStmt) NumInput() int { return s.inner.NumInput() }

func (s *snapshotCountStmt) Exec(args []driver.Value) (driver.Result, error) {
	return s.inner.Exec(args) //nolint:staticcheck // driver.Stmt 契约必需方法,兜底转发
}

func (s *snapshotCountStmt) Query(args []driver.Value) (driver.Rows, error) {
	if isSnapshotSelect(s.q) {
		snapshotReads.Add(1)
	}
	return s.inner.Query(args) //nolint:staticcheck // driver.Stmt 契约必需方法,兜底转发
}

// TestEvaluateProvider_单渠道一次评估快照读库一次 M17 读放大守卫:查询落库后的快照
// 单读分发给源错误判定/估算/骤降转移,单渠道一次评估对 provider_balances 恰好读 1 次
// (此前 evaluateSourceError/observe/cliffTransitionsOf 各读一次)。
func TestEvaluateProvider_单渠道一次评估快照读库一次(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	path := filepath.Join(dir, "count.db")
	// 真库先行建 schema(migrate 为 store 私有),随即让位给计数连接
	realDB, err := store.Open(ctx, path)
	if err != nil {
		t.Fatalf("开真库: %v", err)
	}
	if err := realDB.Close(); err != nil {
		t.Fatalf("关真库: %v", err)
	}
	countOnce.Do(func() {
		sql.Register("balance-snapshot-count", &snapshotCountDriver{inner: &sqlite.Driver{}})
	})
	countDB, err := sql.Open("balance-snapshot-count",
		path+"?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)&_pragma=foreign_keys(ON)")
	if err != nil {
		t.Fatalf("开计数库: %v", err)
	}
	t.Cleanup(func() { _ = countDB.Close() })
	countDB.SetMaxOpenConns(1) // 与 store.Open 同纪律:单文件库单连接

	stub := newBalanceStub(t, 200, `{"is_available":true,"balance_infos":[{"currency":"CNY","total_balance":"110.00"}]}`)
	svc := NewService(ctx, Options{
		DB:     countDB,
		Logger: testLogger(t),
		Now:    func() time.Time { return time.Now() },
		Sources: func() map[string]ChannelBinding {
			return map[string]ChannelBinding{"ds": {
				Kind:    SourceDeepseek,
				Querier: mustQuerier(t, SourceDeepseek, stub.URL),
				Keys:    []ChannelKey{{ID: "D1", Value: "sk-1"}},
			}}
		},
	})
	t.Cleanup(func() { svc.Close() })
	seedUsageDB(t, countDB, "ds", 7, 10_000_000_000)

	before := snapshotReads.Load()
	svc.evaluateProvider(ctx, "ds")
	if got := snapshotReads.Load() - before; got != 1 {
		t.Fatalf("单渠道一次评估应恰好读 provider_balances 1 次,实际 %d 次", got)
	}
	// 评估确实完成:查询落库 + 告警状态经单读分发后整表 upsert
	snapRows, err := store.ListBalanceSnapshots(ctx, countDB, "ds")
	if err != nil || len(snapRows) != 1 || snapRows[0].BalanceCredits == nil || *snapRows[0].BalanceCredits != 110_000_000_000 {
		t.Fatalf("快照落库失真: %+v %v", snapRows, err)
	}
	states, err := store.ListAlertStates(ctx, countDB, "ds")
	if err != nil || len(states) == 0 {
		t.Fatalf("估算/状态机未随单读推进: %v %+v", err, states)
	}
}

// seedUsageDB 独立于 testEnv 的消耗行种子(计数桩测试无 env 包装)。
func seedUsageDB(t *testing.T, db *sql.DB, provider string, days int, perDay int64) {
	t.Helper()
	now := time.Now()
	rows := make([]store.UsageRow, 0, days)
	for i := 0; i < days; i++ {
		rows = append(rows, store.UsageRow{
			ID: uuidLike(provider, i) + "-c", RequestID: "r", TenantID: "t", APIKeyID: "k",
			Provider: provider, ModelAlias: "m", UpstreamModel: "m",
			Status: "ok", CostCredits: perDay, Currency: "CNY",
			CreatedAt: now.AddDate(0, 0, -i).Truncate(time.Hour),
		})
	}
	if err := store.InsertUsageBatch(context.Background(), db, rows); err != nil {
		t.Fatalf("种子消耗行: %v", err)
	}
}
