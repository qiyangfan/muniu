// Package keypool 承载 per-provider 多 key 调度与三态状态机：smooth WRR 选择；
// 健康度 = 最近 20 次结果 EMA 成功率，有效权重 = weight × max(0.1, 成功率)，下限防饿死。
// 冷却/禁用的进入与退出条件：
//
//	429 → 冷却 Retry-After（缺省 60s，连续次数指数 ×2，上限 30min）
//	5xx → 连续 3 次 → 冷却 30s（成功即清零连续计数）
//	401/403 → 禁用（人工介入级，仅进程重启/改配置退出）
//
// OAuth lane 例外:SyncAccount 以 active 同步原位解除 disabled（凭据轮换后免重启恢复,
// 2184d64 起），不受「仅进程重启/改配置退出」约束。
//
// 时间一律由调用方以 now 参数注入，可确定性测试；并发安全：mutex 内完成选择，O(n)。
package keypool

import (
	"sync"
	"time"
)

// Outcome 上游调用结果分类，报告给池以更新状态与健康度。
type Outcome int

// 结果分类常量。Failure 为通用失败（拨号/超时/断流等），只记 EMA，不触发任何冷却计数。
// OutcomeCreditExhausted 恒追加在尾部（持久化与调用点零扰动）：上游欠费证据（402 /
// insufficient_quota 封闭白名单），独立于限流桶的阶梯冷却，充值即恢复的暂态。
const (
	OutcomeSuccess         Outcome = iota
	OutcomeRateLimited             // 429
	OutcomeServerError             // 5xx（计数，连续 3 次冷却）
	OutcomeAuthFailed              // 401/403（禁用）
	OutcomeFailure                 // 通用失败（仅 EMA）
	OutcomeCreditExhausted         // 欠费（独立桶：30m→1h→2h 封顶阶梯，余额回写可提前释放）
)

// KeyInput 构造入参：一把 key 的标识、明文与权重。
type KeyInput struct {
	ID     string
	Value  string
	Weight int
}

// Key 被选中的键，对外仅暴露标识与明文；状态在池内，调用方经 Report 回填。
type Key struct {
	ID    string
	Value string
}

// emaWindow 健康度窗口：最近 20 次结果。
const emaWindow = 20

// 冷却/退避相关常量。
const (
	base429        = 60 * time.Minute / 60 // 60s
	max429         = 30 * time.Minute
	consec5xxLimit = 3
	cooldown5xx    = 30 * time.Second
	emaFloor       = 0.1

	// 欠费桶阶梯:30 分钟起步、连续 ×2、2 小时封顶。封顶只兜「无余额源渠道」的自愈上界——
	// API key 充值即恢复(订阅窗口世界的 7d 阶梯不适用),有余额源的 key 由回写提前释放。
	creditBase   = 30 * time.Minute
	creditMax    = 2 * time.Hour
	creditLadder = 2
	// persistMinCooldown 达到此值的冷却才落库(欠费桶全程、429 桶后段);瞬态(5xx 30s/
	// 429 前段)不落库防写放大。
	persistMinCooldown = 5 * time.Minute
)

// 冷却桶标签:欠费回写(充值释放)只作用于 credit 桶;持久化按桶恢复阶梯计数。
const (
	bucketCredit = "credit"
	bucketRate   = "rate"
)

// keyState 单把 key 的全部状态，访问须持 Pool.mu。
type keyState struct {
	id, value string
	weight    float64
	current   float64 // smooth WRR 当前权重

	disabled                               bool
	untilCredit, untilRate, untilTransient time.Time // 三桶独立截止;任一活跃即不可用
	consec429                              int
	consec5xx                              int
	consecCredit                           int // 欠费桶连续计数（阶梯推进依据），成功或充值回写清零

	ema     [emaWindow]bool // true=成功
	emaIdx  int
	emaFill int

	persistSeq int64 // 持久化事件单调序号（锁内递增；重启由行播种，守卫锁外落库乱序）
}

// CooldownRecord 冷却持久化记录形态（store 行 ↔ 池状态双向载体）。
type CooldownRecord struct {
	KeyID  string
	Bucket string // credit | rate
	Until  time.Time
	Consec int
	Seq    int64 // 事件单调序号（乱序守卫依据；重启时由行播种进 keyState）
}

// CooldownSink 冷却持久化出口（装配注入 store 实现）：仅在 ≥persistMinCooldown 的状态
// 迁移时调用，失败由实现方留痕，池不重试、不阻塞热路径、绝不在持锁状态下写入。
// seq 为该键事件单调序号（锁内递增），store 侧据此裁决锁外落库的完成乱序。
type CooldownSink interface {
	SaveCooldown(provider, keyID, bucket string, until time.Time, consec int, seq int64) error
}

// WithSink 注入持久化出口并返回池本身（装配链式）。provider 为行主键的一半。
func (p *Pool) WithSink(provider string, sink CooldownSink) *Pool {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.provider, p.sink = provider, sink
	return p
}

// LoadCooldowns 启动恢复：按桶恢复未到期记录（至时刻/阶梯计数各自独立）。
func (p *Pool) LoadCooldowns(rows []CooldownRecord, now time.Time) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, r := range rows {
		k := p.byID(r.KeyID)
		if k == nil {
			continue
		}
		// 序号播种先于过期过滤:过期行同样抬高基线,否则重启后新事件被 DB 旧守卫压住
		if r.Seq > k.persistSeq {
			k.persistSeq = r.Seq
		}
		if !r.Until.After(now) {
			continue
		}
		switch r.Bucket {
		case bucketCredit:
			k.untilCredit, k.consecCredit = r.Until, r.Consec
		case bucketRate:
			k.untilRate, k.consec429 = r.Until, r.Consec
		}
	}
}

// KeyIDs 池内全部键 ID（拓扑替换后 store 孤儿行对账清理用），顺序稳定。
func (p *Pool) KeyIDs() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := make([]string, 0, len(p.keys))
	for _, k := range p.keys {
		out = append(out, k.id)
	}
	return out
}

// RecordCreditExhausted 余额回写联动（幂等）：
//   - exhausted=true：欠费进入/推进欠费桶；冷却中重复回写不推进阶梯、不刷新至时刻；
//   - exhausted=false：充值即恢复——欠费桶冷却立即解除且阶梯清零；rate 桶不受影响。
//   - 未知 keyID 零作用；余额事件不写 EMA（评估结论与请求质量正交）。
func (p *Pool) RecordCreditExhausted(keyID string, exhausted bool, now time.Time) {
	if p == nil {
		return
	}
	p.mu.Lock()
	k := p.byID(keyID)
	if k == nil {
		p.mu.Unlock()
		return
	}
	var ev *cooldownEvent
	if exhausted {
		// 幂等：credit 桶冷却中重复回写零作用
		if now.Before(k.untilCredit) {
			p.mu.Unlock()
			return
		}
		k.consecCredit++
		enterCreditCooldown(k, now)
		ev = p.persistBucketLocked(k, bucketCredit, now)
	} else if !k.untilCredit.IsZero() || k.consecCredit > 0 { // 充值恢复只解除 credit 桶，rate/transient 不受影响
		k.consecCredit = 0
		k.untilCredit = time.Time{}
		ev = p.clearBucketLocked(k, bucketCredit)
	} else {
		k.consecCredit = 0
	}
	p.mu.Unlock()
	p.persist(ev)
}

// emaRate 成功率；样本不足按乐观 1.0，初始不惩罚。
func (k *keyState) emaRate() float64 {
	if k.emaFill == 0 {
		return 1
	}
	ok := 0
	for i := 0; i < k.emaFill; i++ {
		if k.ema[i] {
			ok++
		}
	}
	return float64(ok) / float64(k.emaFill)
}

// Pool 单 provider 的 key 池，进程内单例，装配层构建。
type Pool struct {
	mu       sync.Mutex
	keys     []*keyState
	provider string // 持久化行主键一半（WithSink 注入；装配期一次定型，此后只读）
	sink     CooldownSink

	// 策略化调度状态(ADR-0029,均装配/观测旁路写入,Pick 锁内只读):
	strategy  Strategy                 // 调度策略(空/weighted = 现状 smooth WRR 逐字节)
	quotaKind string                   // 渠道额度源声明(claude-oauth 才启用 429 证据冷却)
	windows   map[string][]WindowObs   // 成员共享窗口档案(按 kind 合并)
	spent     map[string]int64         // 归因已结算消耗投影(least_used)
	balances  map[string]memberBalance // 余额投影(remaining 代理)
}

// cooldownEvent 一次需要落库的冷却状态迁移（≥persistMinCooldown 或清除语义）。
type cooldownEvent struct {
	keyID  string
	bucket string
	until  time.Time
	consec int
	seq    int64 // 事件单调序号(乱序守卫)
}

// NewPool 构造池；weight 缺省 1。
func NewPool(inputs []KeyInput) *Pool {
	p := &Pool{
		windows:  map[string][]WindowObs{},
		spent:    map[string]int64{},
		balances: map[string]memberBalance{},
	}
	for _, in := range inputs {
		w := in.Weight
		if w <= 0 {
			w = 1
		}
		p.keys = append(p.keys, &keyState{id: in.ID, value: in.Value, weight: float64(w), current: float64(w)})
	}
	return p
}

// Pick 选一把可用 key：过滤禁用与冷却中,再按声明策略排序——weighted(缺省)做
// 「有效权重 = weight × max(0.1, EMA)」smooth WRR(与升级前逐字节一致);sequential 取
// 声明序首可用;least_used/remaining/soonest_reset 按各自判据降/升序(判据缺失按有效
// 权重兜底,声明序稳定)。全部不可用返回 nil(上层据此判定候选耗尽);nil 池安全返回 nil。
// 策略只改这里的排序,状态机迁移在 Report 路径,与策略正交。
func (p *Pool) Pick(now time.Time) *Key {
	if p == nil {
		return nil
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	switch p.strategy {
	case StrategySequential:
		return p.pickSequentialLocked(now)
	case StrategyLeastUsed, StrategyRemaining, StrategySoonestReset:
		return p.pickRankedLocked(now)
	default:
		return p.pickWeightedLocked(now)
	}
}

// pickWeightedLocked 现状 smooth WRR(逐字节等价契约,金标准测试钉住,勿改行为)。
func (p *Pool) pickWeightedLocked(now time.Time) *Key {
	total := 0.0
	best := -1
	bestCur := 0.0
	for i, k := range p.keys {
		if !k.available(now) {
			continue
		}
		eff := k.weight * emaRateFloor(k)
		k.current += eff // smooth WRR：每轮累加有效权重
		total += eff
		if best == -1 || k.current > bestCur {
			best, bestCur = i, k.current
		}
	}
	if best == -1 || total == 0 {
		return nil
	}
	k := p.keys[best]
	k.current -= total // 选中者扣减全池总权重，下轮让位
	return &Key{ID: k.id, Value: k.value}
}

// emaRateFloor EMA 成功率带下限，防饿死。
func emaRateFloor(k *keyState) float64 {
	r := k.emaRate()
	if r < emaFloor {
		return emaFloor
	}
	return r
}

// Report 回填调用结果并推进状态机。retryAfter 为上游 429 的 Retry-After，可为 0。
// ≥persistMinCooldown 的桶迁移在锁外同步落库（低频事件 + µs 级 UPSERT，失败由 sink 留痕）。
func (p *Pool) Report(k *Key, outcome Outcome, now time.Time, retryAfter time.Duration) {
	if p == nil || k == nil {
		return
	}
	p.mu.Lock()
	st := p.byID(k.ID)
	if st == nil {
		p.mu.Unlock()
		return
	}
	events := p.applyOutcomeLocked(st, outcome, now, retryAfter)
	p.mu.Unlock()
	for _, ev := range events {
		p.persist(ev)
	}
}

// applyOutcomeLocked 单次结果的状态迁移;成功路径顺带清理已到期桶。
func (p *Pool) applyOutcomeLocked(st *keyState, outcome Outcome, now time.Time,
	retryAfter time.Duration) []*cooldownEvent {
	var events []*cooldownEvent
	switch outcome {
	case OutcomeSuccess:
		reportSuccess(st)
		events = p.clearExpiredLocked(st, now)
	case OutcomeRateLimited:
		st.consec429++
		st.record(false)
		// 订阅 429 证据冷却优先(ADR-0029):claude-oauth 渠道、无 Retry-After、持未过期
		// 窗口重置证据 → 冷却至重置时刻;未采用时既有指数阶梯。只改池记忆,分类/换道零扰动。
		if retryAfter <= 0 && p.enterEvidenceRateCooldownLocked(st, now) {
			// 证据采用
		} else {
			enterRateCooldown(st, now, retryAfter)
		}
		events = append(events, p.persistBucketLocked(st, bucketRate, now))
	case OutcomeCreditExhausted:
		st.consecCredit++
		st.record(false)
		enterCreditCooldown(st, now)
		events = append(events, p.persistBucketLocked(st, bucketCredit, now))
	case OutcomeServerError:
		reportServerError(st, now)
	case OutcomeAuthFailed:
		st.disabled = true
		st.record(false)
	default:
		st.record(false)
	}
	return events
}

// clearExpiredLocked 成功即清理已到期的桶状态与持久行;未到期桶保持原状,
// 成功语义只清零阶梯,不提前解除限频/欠费冷却。transient 不落库,仅清内存。
func (p *Pool) clearExpiredLocked(st *keyState, now time.Time) []*cooldownEvent {
	var events []*cooldownEvent
	if !st.untilCredit.IsZero() && !st.untilCredit.After(now) {
		st.untilCredit = time.Time{}
		events = append(events, p.clearBucketLocked(st, bucketCredit))
	}
	if !st.untilRate.IsZero() && !st.untilRate.After(now) {
		st.untilRate = time.Time{}
		events = append(events, p.clearBucketLocked(st, bucketRate))
	}
	if !st.untilTransient.IsZero() && !st.untilTransient.After(now) {
		st.untilTransient = time.Time{}
	}
	return events
}

// available 非禁用且三个冷却桶均未到期。
func (k *keyState) available(now time.Time) bool {
	return !k.disabled && !now.Before(k.untilCredit) && !now.Before(k.untilRate) && !now.Before(k.untilTransient)
}

// latestCooldown 三桶中最晚的截止时刻(观测用)。
func (k *keyState) latestCooldown() time.Time {
	until := k.untilCredit
	if k.untilRate.After(until) {
		until = k.untilRate
	}
	if k.untilTransient.After(until) {
		until = k.untilTransient
	}
	return until
}

// reportSuccess 成功即清零全部连续计数；各桶按自身截止时刻自然到期，不互相取消。
func reportSuccess(st *keyState) {
	st.consec429, st.consec5xx, st.consecCredit = 0, 0, 0
	st.record(true)
}

// reportServerError 5xx 连续计数，达阈值进入 30s transient 桶并清零连续计数。
func reportServerError(st *keyState, now time.Time) {
	st.consec5xx++
	st.record(false)
	if st.consec5xx < consec5xxLimit {
		return
	}
	st.consec5xx = 0
	if until := now.Add(cooldown5xx); until.After(st.untilTransient) {
		st.untilTransient = until
	}
}

// enterRateCooldown 进入 rate 桶：Retry-After 优先，否则 60s × 2^(连续次数-1) 封顶 30min。
func enterRateCooldown(st *keyState, now time.Time, retryAfter time.Duration) {
	delay := retryAfter
	if delay <= 0 {
		delay = ladderDelay(base429, st.consec429, 2, max429)
	}
	if until := now.Add(delay); until.After(st.untilRate) {
		st.untilRate = until
	}
}

// enterCreditCooldown 进入 credit 桶：30m × 2^(连续次数-1) 封顶 2h；至时刻只增不退。
func enterCreditCooldown(st *keyState, now time.Time) {
	delay := ladderDelay(creditBase, st.consecCredit, creditLadder, creditMax)
	if until := now.Add(delay); until.After(st.untilCredit) {
		st.untilCredit = until
	}
}

// ladderDelay 指数阶梯：base × factor^(consec-1)，封顶 max；倍推到顶即停，防溢出。
func ladderDelay(base time.Duration, consec, factor int, max time.Duration) time.Duration {
	delay := base
	for i := 1; i < consec && delay < max; i++ {
		delay *= time.Duration(factor)
	}
	if delay > max {
		delay = max
	}
	return delay
}

// persist 持久化事件在锁外同步执行（调用方已 Unlock；provider/sink 装配期定型后只读）。
// 同步的代价边界:发生点在响应已写出后的 handler 尾部,不占客户端时延;与计量共用单连接,
// 写冲突最坏等待 busy_timeout(5s);事件低频(欠费桶全程/rate 长冷却),异步 sink 的
// 生命周期与丢弃复杂度不值。失败静默交 sink 留痕:恢复窗口 = 下一次迁移或重启加载。
// ev.seq 经 store 的 ev_seq 守卫裁决锁外落库乱序(迟到的旧事件被行级忽略)。
func (p *Pool) persist(ev *cooldownEvent) {
	if ev == nil || p.sink == nil {
		return
	}
	_ = p.sink.SaveCooldown(p.provider, ev.keyID, ev.bucket, ev.until, ev.consec, ev.seq)
}

// persistBucketLocked 持锁判定桶迁移是否需要落库：credit 全程、rate 仅 ≥persistMinCooldown
// 的长冷却、transient 不落库。
func (p *Pool) persistBucketLocked(st *keyState, bucket string, now time.Time) *cooldownEvent {
	if p.sink == nil {
		return nil
	}
	var until time.Time
	consec := 0
	switch bucket {
	case bucketCredit:
		until, consec = st.untilCredit, st.consecCredit
	case bucketRate:
		until, consec = st.untilRate, st.consec429
	default:
		return nil
	}
	if until.IsZero() || !until.After(now) {
		return nil
	}
	if bucket == bucketRate && until.Sub(now) < persistMinCooldown {
		return nil
	}
	st.persistSeq++
	return &cooldownEvent{keyID: st.id, bucket: bucket, until: until, consec: consec, seq: st.persistSeq}
}

// clearBucketLocked 生成单桶清除事件(store 按 provider/key/bucket 删行,不影响其他桶)。
func (p *Pool) clearBucketLocked(st *keyState, bucket string) *cooldownEvent {
	if p.sink == nil {
		return nil
	}
	st.persistSeq++
	return &cooldownEvent{keyID: st.id, bucket: bucket, seq: st.persistSeq}
}

func (k *keyState) record(success bool) {
	k.ema[k.emaIdx] = success
	k.emaIdx = (k.emaIdx + 1) % emaWindow
	if k.emaFill < emaWindow {
		k.emaFill++
	}
}

// StateOf 键当前状态（观测/测试用）：healthy | cooldown | disabled。
func (p *Pool) StateOf(id string, now time.Time) string {
	p.mu.Lock()
	defer p.mu.Unlock()
	k := p.byID(id)
	if k == nil {
		return "unknown"
	}
	switch {
	case k.disabled:
		return "disabled"
	case k.latestCooldown().After(now):
		return "cooldown"
	default:
		return "healthy"
	}
}

// CooldownRemain 剩余冷却时长，未冷却返回 0（观测/测试用）。
func (p *Pool) CooldownRemain(id string, now time.Time) time.Duration {
	p.mu.Lock()
	defer p.mu.Unlock()
	k := p.byID(id)
	if k == nil {
		return 0
	}
	until := k.latestCooldown()
	if !until.After(now) {
		return 0
	}
	return until.Sub(now)
}

// EMARate 键的 EMA 成功率（观测/测试用）。
func (p *Pool) EMARate(id string) float64 {
	p.mu.Lock()
	defer p.mu.Unlock()
	k := p.byID(id)
	if k == nil {
		return 0
	}
	return k.emaRate()
}

// KeyView 键的只读观测形态:余额观测等旁路消费逐 key 枚举用。
// 经 Snapshot 取得,不走 Pick/Report,与数据面 WRR/冷却语义完全解耦。
type KeyView struct {
	ID       string
	Value    string
	Disabled bool
}

// Snapshot 池内全部键的只读快照,顺序稳定,零运行态副作用。
func (p *Pool) Snapshot() []KeyView {
	if p == nil {
		return nil
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	out := make([]KeyView, 0, len(p.keys))
	for _, k := range p.keys {
		out = append(out, KeyView{ID: k.id, Value: k.value, Disabled: k.disabled})
	}
	return out
}

// PoolAvailability 池级可用性只读快照:用于池耗尽信封的最早恢复与原因分级。
type PoolAvailability struct {
	Available      bool      // 是否存在可服务 key
	Earliest       time.Time // 全部不可用时最早的恢复时刻(禁用键不贡献)
	AllRateLimited bool      // 全部不可用原因均为限频/欠费计时(无禁用/5xx)
}

// Availability 池级可用性(只读,不触碰调度状态)。
func (p *Pool) Availability(now time.Time) PoolAvailability {
	if p == nil {
		return PoolAvailability{}
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.keys) == 0 {
		return PoolAvailability{}
	}
	var av PoolAvailability
	av.AllRateLimited = true
	for _, k := range p.keys {
		if k.available(now) {
			return PoolAvailability{Available: true}
		}
		if k.disabled {
			av.AllRateLimited = false
			continue
		}
		if k.untilTransient.After(now) {
			av.AllRateLimited = false
		}
		until := k.latestCooldown()
		if until.After(now) && (av.Earliest.IsZero() || until.Before(av.Earliest)) {
			av.Earliest = until
		}
	}
	return av
}

// ProbeKey 探针取样键视图(只读):健康探针只消费可服务 key,不触碰调度状态。
type ProbeKey struct {
	ID    string
	Value string
}

// ProbeKeys 当前可服务的 key(非禁用且不在冷却期),顺序稳定、零运行态副作用。
// 与 Snapshot 分开:探针不应看到禁用/冷却键,balance 等旁路仍消费完整快照。
func (p *Pool) ProbeKeys(now time.Time) []ProbeKey {
	if p == nil {
		return nil
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	out := make([]ProbeKey, 0, len(p.keys))
	for _, k := range p.keys {
		if !k.available(now) {
			continue
		}
		out = append(out, ProbeKey{ID: k.id, Value: k.value})
	}
	return out
}

// byID 查键状态，调用方须持 mu。
func (p *Pool) byID(id string) *keyState {
	for _, k := range p.keys {
		if k.id == id {
			return k
		}
	}
	return nil
}

// StateCounts 全池状态计数（观测/metrics 用）：healthy/cooldown/disabled。
func (p *Pool) StateCounts(now time.Time) map[string]int {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := map[string]int{}
	for _, k := range p.keys {
		switch {
		case k.disabled:
			out["disabled"]++
		case k.latestCooldown().After(now):
			out["cooldown"]++
		default:
			out["healthy"]++
		}
	}
	return out
}

// SyncAccount 账号凭据同步(刷新器/装配回调,oauth-subscription-lane 契约):value 非空
// 时原位替换——池内后续 Pick 即取新凭据,零重启零拓扑操作;active 控制可用性(false =
// 收缩,禁用语义与 OutcomeAuthFailed 同源,恢复由下一轮同步解除)。仅作用于已存在成员,
// 未知 ID 零作用;调度状态机(WRR/冷却)零特例,本方法不触碰记账字段。
func (p *Pool) SyncAccount(id, value string, active bool) {
	if p == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	k := p.byID(id)
	if k == nil {
		return
	}
	if value != "" {
		k.value = value
	}
	k.disabled = !active
}

// PickWithHint 会话亲和提示选中(ADR-0020):hint 键健康(非禁用/冷却)时直取——亲和
// 是对既有分配的复用,不消耗 WRR 虚拟权重记账;hint 空/未知/不健康退回 Pick。
func (p *Pool) PickWithHint(hintKeyID string, now time.Time) *Key {
	if p == nil || hintKeyID == "" {
		return p.Pick(now)
	}
	p.mu.Lock()
	for _, k := range p.keys {
		if k.id == hintKeyID && k.available(now) {
			p.mu.Unlock()
			return &Key{ID: k.id, Value: k.value}
		}
	}
	p.mu.Unlock()
	return p.Pick(now)
}
