package health

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"github.com/solvela/muniu/internal/obskit"
)

// rfc3339 状态快照时刻序列化(秒级 UTC);实现单源 obskit.RFC3339。
func rfc3339(t time.Time) string { return obskit.RFC3339(t) }

// ratioText 毫单位比率人类文案(667 → "66.7%")。
func ratioText(milli int64) string { return fmt.Sprintf("%.1f%%", float64(milli)/10) }

// boolToInt 布尔计数。
func boolToInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

// Channel 渠道探针运行态(装配层从拓扑快照构建,运行期动态读取感知热替换)。
type Channel struct {
	Name       string
	Adapter    string
	BaseURL    string
	Auth       string       // anthropic 桥接鉴权形态;空 = 缺省 x-api-key
	ProbeModel string       // 非空 = 启用付费推理探针(声明制)
	FreeProbe  bool         // 免费控制面探针开关(装配期已按适配器能力与退订声明归一)
	Outbound   *http.Client // 渠道声明出站代理 client(装配期按 proxy_url 解析);nil = 默认 client(env 语义)
	Keys       []ChannelKey
}

// ChannelKey 渠道 key 取值(装配层从 keypool 快照映射,health 不依赖 keypool)。
type ChannelKey struct {
	ID    string
	Value string
}

// Options 健康管理器装配参数;零值经 NewManager 兜底缺省。
type Options struct {
	Interval            time.Duration // 探针间隔,缺省 300s
	Timeout             time.Duration // 探针单次超时,缺省 10s
	FailureThreshold    int           // 连续失败阈值,缺省 2
	OpenFor             time.Duration // 熔断时长(degraded 计时),缺省 300s
	SwitchWindow        time.Duration // 别名换道率窗口,缺省 300s
	SwitchMinSamples    int           // 换道率最低样本数,缺省 20
	SwitchRateMilli     int64         // 换道率越线阈值,缺省 300
	HalfOpenMaxInflight int           // 半开并发试探上限,-1=缺省 1,0=不限
	PassiveWindow       time.Duration // 被动失败率窗口,缺省 300s
	PassiveMinSamples   int           // 被动窗口最低样本数,缺省 20
	PassiveRateMilli    int64         // 被动失败率越线阈值,缺省 300
	Logger              *slog.Logger
	Now                 func() time.Time
	Client              *http.Client // 探针 HTTP 客户端(测试注入)
	// Sources 运行期渠道拓扑(感知热替换):渠道名 → 探针参数与 key 取值。
	Sources func() map[string]Channel
	// Emit 状态迁移事件出口(装配层转 alerting 管道);nil = 仅落状态不通知。
	Emit func(Event)
}

// Manager 渠道健康管理器:探针循环 + 被动统计入口 + 状态机持有者。
// 循环纪律照 balance Service 先例:启动即首轮、间隔推进、单渠道 panic 隔离、优雅停止。
type Manager struct {
	opts   Options
	log    *slog.Logger
	ctx    context.Context
	cancel context.CancelFunc
	stop   chan struct{}
	// stopOnce Close 幂等护栏:双调 Close(正常关停 + 超时兜底路径并发触发)不得对
	// 已关闭的 stop 通道二次 close(panic);形态对齐 balance Service。
	stopOnce  sync.Once
	startOnce sync.Once
	done      chan struct{}

	mu       sync.Mutex
	channels map[string]*channelState // 渠道名 → 聚合运行态(键空间:渠道名)
	aliases  map[string]*aliasState   // 别名 → 换道率运行态(键空间:别名,与渠道名不同源)
	client   *http.Client
}

// channelState 单渠道运行态聚合:状态机 + 被动失败率窗口 + 探针轮换下标 + 半开在途试探。
// 四者生命周期同源于渠道名键空间,GC 一次 delete 全清,不再留幽灵字段。
type channelState struct {
	st       *ProviderState
	passive  *fixedWindow // 渠道被动失败率窗口(首次被动信号惰性创建)
	probeIdx int          // 探针取样轮换下标
	trial    int          // 半开期在途试探数
}

// aliasState 单别名换道率运行态:窗口 + switch_rate_exceeded 触发态(单次发射/回落解除);
// lastActive 供 GC 按信号新鲜度清理热替换移除的别名。
type aliasState struct {
	win        *fixedWindow
	firing     bool
	lastActive time.Time
}

// NewManager 构造并兜底缺省;调用方随后 Start()。
func NewManager(ctx context.Context, opts Options) *Manager {
	opts = managerDefaults(opts)
	ctx, cancel := context.WithCancel(ctx)
	return &Manager{
		opts: opts, log: opts.Logger, ctx: ctx, cancel: cancel,
		stop: make(chan struct{}), done: make(chan struct{}),
		channels: map[string]*channelState{},
		aliases:  map[string]*aliasState{},
		client:   opts.Client,
	}
}

// managerDefaults 零值兜底:<=0 视为未配置;默认 client 超时对齐探针超时。
func managerDefaults(opts Options) Options {
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	opts.Interval = positiveDur(opts.Interval, 5*time.Minute)
	opts.Timeout = positiveDur(opts.Timeout, 10*time.Second)
	opts.OpenFor = positiveDur(opts.OpenFor, 5*time.Minute)
	opts.SwitchWindow = positiveDur(opts.SwitchWindow, 5*time.Minute)
	opts.FailureThreshold = positiveInt(opts.FailureThreshold, 2)
	opts.SwitchMinSamples = positiveInt(opts.SwitchMinSamples, 20)
	opts.SwitchRateMilli = positiveInt64(opts.SwitchRateMilli, 300)
	if opts.HalfOpenMaxInflight < 0 {
		opts.HalfOpenMaxInflight = 1
	}
	opts.PassiveWindow = positiveDur(opts.PassiveWindow, 5*time.Minute)
	opts.PassiveMinSamples = positiveInt(opts.PassiveMinSamples, 20)
	opts.PassiveRateMilli = positiveInt64(opts.PassiveRateMilli, 300)
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if opts.Client == nil {
		opts.Client = &http.Client{Timeout: opts.Timeout}
	}
	return opts
}

func positiveDur(v, def time.Duration) time.Duration {
	return obskit.DefaultDur(v, def)
}

func positiveInt(v, def int) int {
	return obskit.DefaultInt(v, def)
}

func positiveInt64(v, def int64) int64 {
	return obskit.DefaultInt64(v, def)
}

// Start 启动探针循环(启动即首轮,不等首个间隔)。
func (m *Manager) Start() { m.startOnce.Do(func() { go m.loop() }) }

// Close 优雅停止;幂等,可安全双调(等待循环退出与超时兜底语义同 balance Service)。
func (m *Manager) Close() {
	m.stopOnce.Do(func() {
		close(m.stop)
		m.cancel()
	})
	m.startOnce.Do(func() { close(m.done) })
	select {
	case <-m.done:
	case <-time.After(m.opts.Timeout + 2*time.Second):
		m.log.Warn("健康探针循环停止超时,继续退出")
	}
}

func (m *Manager) loop() {
	defer close(m.done)
	m.tick(m.ctx)
	ticker := time.NewTicker(m.opts.Interval)
	defer ticker.Stop()
	for {
		select {
		case <-m.stop:
			return
		case <-m.ctx.Done():
			return
		case <-ticker.C:
			m.tick(m.ctx)
		}
	}
}

// tick 一轮探针:逐渠道免费/付费探针 + open 到期转半开推进;单渠道 panic 隔离。
func (m *Manager) tick(ctx context.Context) {
	if m.opts.Sources == nil {
		return
	}
	for name, ch := range m.opts.Sources() {
		m.probeChannel(ctx, name, ch)
	}
	// 状态 GC:热替换移除的渠道/别名不再有任何信号触达,超期清理,防幽灵渠道永驻管理面。
	// 纯按信号新鲜度清理(不比對 Sources):热替换新增渠道靠真实流量触达保持,被动统计不受影响。
	now := m.opts.Now()
	staleAfter := 10 * m.opts.Interval
	m.mu.Lock()
	for name, cs := range m.channels {
		if now.Sub(cs.st.LastActiveAt) >= staleAfter {
			delete(m.channels, name) // 聚合体整删:状态/被动窗口/轮换下标/在途试探同生命周期
		}
	}
	for alias, as := range m.aliases {
		if now.Sub(as.lastActive) >= staleAfter {
			delete(m.aliases, alias) // 别名窗口与触发态同生命周期
		}
	}
	m.mu.Unlock()
}

// probeChannel 单渠道一轮探针(panic 隔离);无可用 key 时跳过主动探针,仍推进半开计时。
func (m *Manager) probeChannel(ctx context.Context, name string, ch Channel) {
	defer func() {
		if r := recover(); r != nil {
			m.log.Error("健康探针 panic(已按渠道隔离)", "provider", name, "error_detail", fmt.Sprint(r))
		}
	}()
	if ch.FreeProbe && ProbeSupported(ch.Adapter) && len(ch.Keys) > 0 {
		oc, class := m.freeProbe(ctx, ch)
		m.applyProbe(name, oc, class, ReasonControlPlane)
	}
	if ch.ProbeModel != "" && InferenceProbeSupported(ch.Adapter) && len(ch.Keys) > 0 {
		oc, class := m.inferenceProbe(ctx, ch)
		m.applyProbe(name, oc, class, ReasonInference)
	}
	m.advanceTick(name)
}

// applyProbe 状态机推进 + 事件出口(探针侧)。
func (m *Manager) applyProbe(name string, oc ProbeOutcome, class string, layer Reason) {
	now := m.opts.Now()
	m.mu.Lock()
	cs := m.channelOf(name)
	ns, ev := applyProbe(*cs.st, oc, class, layer, now, m.opts.FailureThreshold, m.opts.OpenFor)
	cs.st = &ns
	m.mu.Unlock()
	m.emitEvent(ev)
}

// advanceTick open 计时到期转半开(无事件)。
func (m *Manager) advanceTick(name string) {
	now := m.opts.Now()
	m.mu.Lock()
	cs := m.channelOf(name)
	ns := applyTick(*cs.st, now)
	cs.st = &ns
	m.mu.Unlock()
}

// channelOf 取或初始化渠道聚合运行态(调用方持锁)。
func (m *Manager) channelOf(name string) *channelState {
	if cs, ok := m.channels[name]; ok {
		return cs
	}
	cs := &channelState{st: &ProviderState{Provider: name}}
	m.channels[name] = cs
	return cs
}

// TrialAcquire 半开期试探名额:非半开恒放行;半开期超过上限拒绝(调用方快速失败)。
func (m *Manager) TrialAcquire(name string) bool {
	if m == nil {
		return true
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	cs, ok := m.channels[name]
	if !ok || cs.st.Phase != PhaseHalfOpen {
		return true
	}
	if m.opts.HalfOpenMaxInflight > 0 && cs.trial >= m.opts.HalfOpenMaxInflight {
		return false
	}
	cs.trial++
	return true
}

// TrialRelease 释放半开试探名额(所有出口必须调用;非半开期无副作用)。
func (m *Manager) TrialRelease(name string) {
	if m == nil {
		return
	}
	m.mu.Lock()
	if cs, ok := m.channels[name]; ok && cs.trial > 0 {
		cs.trial--
	}
	m.mu.Unlock()
}

// Contracted 渠道是否处于降级收缩态(候选循环据此整路跳过);nil 管理器恒 false。
func (m *Manager) Contracted(name string) bool {
	if m == nil {
		return false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	cs, ok := m.channels[name]
	return ok && cs.st.Contracted()
}

// TrialResult 半开期真实请求试探回填(非半开态 no-op);ok = 该次尝试成功。
func (m *Manager) TrialResult(name string, ok bool) {
	if m == nil {
		return
	}
	now := m.opts.Now()
	m.mu.Lock()
	cs := m.channelOf(name)
	ns, ev := applyTrafficTrial(*cs.st, ok, now, m.opts.OpenFor)
	cs.st = &ns
	m.mu.Unlock()
	m.emitEvent(ev)
}

// AliasRequest 别名请求计数(每请求一次,换道率分母)。
func (m *Manager) AliasRequest(alias string) { m.aliasAdd(alias, 1, 0) }

// AliasSwitch 别名换道计数(每次换道一次,分子)。
func (m *Manager) AliasSwitch(alias string) { m.aliasAdd(alias, 0, 1) }

func (m *Manager) aliasAdd(alias string, total, hit int) {
	if m == nil {
		return
	}
	now := m.opts.Now()
	m.mu.Lock()
	as, ok := m.aliases[alias]
	if !ok {
		as = &aliasState{win: newFixedWindow(m.opts.SwitchWindow, m.opts.SwitchMinSamples, m.opts.SwitchRateMilli)}
		m.aliases[alias] = as
	}
	as.lastActive = now
	breached := as.win.Add(total, hit, now)
	switch {
	case breached && !as.firing:
		as.firing = true
		ratio, _, _ := as.win.Snapshot(now)
		m.mu.Unlock()
		m.emit(&Event{
			Kind: "switch_rate_exceeded", Provider: alias, At: now,
			Summary: "别名 " + alias + " 窗口内换道率越线(" + ratioText(ratio) + "),上游可能部分劣化",
		})
		return
	case !breached && as.firing:
		as.firing = false // 回落解除,重新武装
	}
	m.mu.Unlock()
}

// ProviderTraffic 渠道真实流量结果计数(被动失败率窗口);每 attempt 一次。
func (m *Manager) ProviderTraffic(name string, failed bool) {
	if m == nil {
		return
	}
	now := m.opts.Now()
	m.mu.Lock()
	cs := m.channelOf(name)
	if cs.passive == nil {
		cs.passive = newFixedWindow(m.opts.PassiveWindow, m.opts.PassiveMinSamples, m.opts.PassiveRateMilli)
	}
	breached := cs.passive.Add(1, boolToInt(failed), now)
	ns, ev := applyPassive(*cs.st, breached, now, m.opts.OpenFor)
	cs.st = &ns
	m.mu.Unlock()
	m.emitEvent(ev)
}

func (m *Manager) emitEvent(ev *Event) { m.emit(ev) }

func (m *Manager) emit(ev *Event) {
	if ev == nil || m.opts.Emit == nil {
		return
	}
	m.opts.Emit(*ev)
}

// ProviderView 管理面健康总览单渠道形态。
type ProviderView struct {
	Provider       string `json:"provider"`
	Phase          string `json:"phase"`
	Reason         string `json:"reason,omitempty"`
	FreeProbe      bool   `json:"free_probe"`            // 渠道免费控制面探针是否生效(适配器能力与退订声明归一后)
	ProbeModel     string `json:"probe_model,omitempty"` // 非空 = 付费推理探针已启用(声明制)
	DegradedAt     string `json:"degraded_at,omitempty"`
	OpenUntil      string `json:"open_until,omitempty"`
	RecoveredAt    string `json:"recovered_at,omitempty"`
	LastProbeAt    string `json:"last_probe_at,omitempty"`
	LastProbeOK    *bool  `json:"last_probe_ok"`
	LastProbeClass string `json:"last_probe_class,omitempty"`
}

// AliasView 管理面换道率单别名形态。
type AliasView struct {
	Alias      string `json:"alias"`
	RatioMilli int64  `json:"ratio_milli"`
	Samples    int    `json:"samples"`
	Breached   bool   `json:"breached"`
}

// Snapshot 管理面总览(相位/探针配置与结果/换道率);restart 后零态如实呈现。
func (m *Manager) Snapshot() ([]ProviderView, []AliasView) {
	if m == nil {
		return nil, nil
	}
	now := m.opts.Now()
	// 探针配置取自运行期渠道拓扑(锁外取,配置源自持锁纪律);渠道已移除但状态未过期时归零值。
	var srcs map[string]Channel
	if m.opts.Sources != nil {
		srcs = m.opts.Sources()
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	providers := make([]ProviderView, 0, len(m.channels))
	for _, cs := range m.channels {
		providers = append(providers, providerViewOf(cs.st, srcs))
	}
	aliases := make([]AliasView, 0, len(m.aliases))
	for alias, as := range m.aliases {
		aliases = append(aliases, aliasViewOf(alias, as.win, now))
	}
	return providers, aliases
}

// providerViewOf 单渠道视图;健康态不报原因,时间字段仅非零才透出。
func providerViewOf(st *ProviderState, srcs map[string]Channel) ProviderView {
	v := ProviderView{
		Provider: st.Provider, Phase: st.Phase.String(), LastProbeClass: st.LastProbeClass,
	}
	if ch, ok := srcs[st.Provider]; ok {
		v.FreeProbe = ch.FreeProbe
		v.ProbeModel = ch.ProbeModel
	}
	if st.Phase != PhaseHealthy {
		v.Reason = st.Reason.String()
	}
	v.DegradedAt = optionalRFC3339(st.DegradedAt)
	if st.Phase == PhaseDegraded {
		v.OpenUntil = optionalRFC3339(st.OpenUntil)
	}
	v.RecoveredAt = optionalRFC3339(st.RecoveredAt)
	if st.HasProbe {
		v.LastProbeAt = rfc3339(st.LastProbeAt)
		ok := st.LastProbeOK
		v.LastProbeOK = &ok
	}
	return v
}

// aliasViewOf 单别名换道率视图。
func aliasViewOf(alias string, win *fixedWindow, now time.Time) AliasView {
	ratio, samples, breached := win.Snapshot(now)
	return AliasView{Alias: alias, RatioMilli: ratio, Samples: samples, Breached: breached}
}

// optionalRFC3339 零值时间不透出(空串 = 事件未发生)。
func optionalRFC3339(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return rfc3339(t)
}
