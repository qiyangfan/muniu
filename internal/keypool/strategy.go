// 策略化调度(ADR-0029):策略只替换 Pick 在可用成员间的选择次序;冷却桶、欠费分桶、
// EMA、禁用与 Report 状态机零改动,weighted 缺省与现状 smooth WRR 逐字节一致
// (金标准回归测试钉住)。池按渠道共享,择号判据只消费全账号共享窗口档案;
// 按请求模型分摊的窗口不进池(观测侧过滤),Pick 无模型上下文的现状语义不破坏。
// 排序=单比较器表驱动:各策略共享同一可用性过滤与 Report 路径,接口族是过度结构。
package keypool

import (
	"sort"
	"time"

	"github.com/solvela/muniu/internal/quotakind"
)

// Strategy 调度策略声明;值域与 config.KeyStrategyDecl 同源(装配层传 config 常量)。
type Strategy string

const (
	// StrategyWeighted 保持现状 smooth weighted round robin。
	StrategyWeighted Strategy = "weighted"
	// StrategySequential 按成员声明顺序选择首个可用账号。
	StrategySequential Strategy = "sequential"
	// StrategyLeastUsed 优先选择归因已结算消耗最少的成员。
	StrategyLeastUsed Strategy = "least_used"
	// StrategyRemaining 优先选择共享窗口剩余比例最高的成员。
	StrategyRemaining Strategy = "remaining"
	// StrategySoonestReset 优先选择最近将重置的共享窗口成员。
	StrategySoonestReset Strategy = "soonest_reset"
)

// QuotaKindClaudeOAuth 兼容既有装配常量;来源行为由 quotakind 单源维护。
const QuotaKindClaudeOAuth = quotakind.KindClaudeOAuth

// 观测来源标签(档案只存事实;排序与新鲜期判定不区分来源)。
const (
	SourcePassive = "passive"
	SourceActive  = "active"
)

// defaultFreshness 窗口档案新鲜期缺省:2h = 2× quota 评估缺省间隔(1h);被动源在
// 新鲜窗内无流量时档案自然陈旧回落。
const defaultFreshness = 2 * time.Hour

// WindowObs 一次窗口观测(厂商解析层归一后的统一形态):剩余百分比必填、重置时刻可缺
// (仅百分比源单维落库)。整组替换该成员既有共享窗口档案——观测侧只在本组解析成功时
// 调用,头缺失/解析失败不调用即零覆写。
type WindowObs struct {
	Kind             string    // 窗口种类(5h/daily/weekly/monthly/rolling 等,源侧归一)
	RemainingPercent float64   // 0-100
	ResetAt          time.Time // zero = 源未提供重置时刻
	ObservedAt       time.Time
	Source           string
}

// WindowRecord 持久档案行注入池的形态(store.MemberQuotaRow 投影,装配层转换)。
type WindowRecord struct {
	KeyID string
	WindowObs
}

// memberBalance 余额投影(remaining 代理):逐 key 有效余额与币种。
type memberBalance struct {
	credits  int64
	currency string
}

// MemberBalanceProjection 一个成员的余额代理投影(credits 以币种对应的账面整数存储)。
type MemberBalanceProjection struct {
	Credits  int64
	Currency string
}

// ReplaceMemberSpends 原子替换全池归因消耗投影:一次加锁提交完整快照,Pick 不会看到半新半旧。
func (p *Pool) ReplaceMemberSpends(spend map[string]int64) {
	if p == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	next := make(map[string]int64, len(spend))
	for id, value := range spend {
		if value >= 0 && p.byID(id) != nil {
			next[id] = value
		}
	}
	p.spent = next
}

// ReplaceMemberBalances 原子替换全池余额代理投影:一次加锁提交完整快照,Pick 不会
// 在刷新循环期间把已清除成员与未更新成员混合排序。
func (p *Pool) ReplaceMemberBalances(balances map[string]MemberBalanceProjection) {
	if p == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	next := make(map[string]memberBalance, len(balances))
	for id, value := range balances {
		if value.Credits >= 0 && p.byID(id) != nil {
			next[id] = memberBalance{credits: value.Credits, currency: value.Currency}
		}
	}
	p.balances = next
}

// WithStrategy 注入调度策略(装配链式);非法值防御回落 weighted(装配层已校验,双保险)。
func (p *Pool) WithStrategy(s string) *Pool {
	p.mu.Lock()
	defer p.mu.Unlock()
	switch Strategy(s) {
	case StrategyWeighted, StrategySequential, StrategyLeastUsed, StrategyRemaining, StrategySoonestReset:
		p.strategy = Strategy(s)
	default:
		p.strategy = StrategyWeighted
	}
	return p
}

// WithQuotaKind 注入渠道额度源声明(装配链式);claude-oauth 才启用订阅 429 证据冷却。
func (p *Pool) WithQuotaKind(kind string) *Pool {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.quotaKind = kind
	return p
}

// RecordWindows 观测入池:按窗口种类合并该成员共享窗口档案;同 kind 的新观测覆盖旧行,
// 本次未返回的窗口保留原观测时刻并自然变陈旧。未知 ID 零作用;观测是旁路事实,
// 零冷却、零 EMA、零状态迁移。空切片 = 清档(源摘除/全部字段失义)。
func (p *Pool) RecordWindows(keyID string, obs []WindowObs) {
	if p == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.byID(keyID) == nil {
		return
	}
	if len(obs) == 0 {
		delete(p.windows, keyID)
		return
	}
	current := p.windows[keyID]
	for _, next := range obs {
		matched := false
		for i := range current {
			if current[i].Kind == next.Kind {
				current[i] = next
				matched = true
				break
			}
		}
		if !matched {
			current = append(current, next)
		}
	}
	p.windows[keyID] = current
}

// LoadWindows 启动恢复(store 行直灌):新鲜度在读侧按当前时刻裁决——行携带事实,
// 池按时刻判义,与冷却行恢复同哲学。
func (p *Pool) LoadWindows(recs []WindowRecord) {
	if p == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, r := range recs {
		if p.byID(r.KeyID) == nil {
			continue
		}
		p.windows[r.KeyID] = append(p.windows[r.KeyID], r.WindowObs)
	}
}

// SetMemberSpent 归因投影(least_used):覆盖式更新该成员已结算消耗;credits<0 视为清除。
func (p *Pool) SetMemberSpent(keyID string, credits int64) {
	if p == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.byID(keyID) == nil {
		return
	}
	if credits < 0 {
		delete(p.spent, keyID)
		return
	}
	p.spent[keyID] = credits
}

// SetMemberBalance 余额投影(remaining 代理):逐 key 有效余额;币种参与渠道一致性守卫
// (混杂即全渠道代理失守);credits<0 清除投影。
func (p *Pool) SetMemberBalance(keyID string, credits int64, currency string) {
	if p == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.byID(keyID) == nil {
		return
	}
	if credits < 0 {
		delete(p.balances, keyID)
		return
	}
	p.balances[keyID] = memberBalance{credits: credits, currency: currency}
}

// pickSequentialLocked 声明序取首可用;不做轮转、不消费权重,恢复后严格回队首。
func (p *Pool) pickSequentialLocked(now time.Time) *Key {
	for _, k := range p.keys {
		if k.available(now) {
			return &Key{ID: k.id, Value: k.value}
		}
	}
	return nil
}

// rankedCand 带策略排序判据的可用成员。
type rankedCand struct {
	idx, order int
	spend      int64
	remaining  float64
	reset      time.Time
	eff        float64
}

// pickRankedLocked 收集有策略判据的可用成员并排序;没有可比较判据时回落现状 smooth WRR。
func (p *Pool) pickRankedLocked(now time.Time) *Key {
	proxy := p.balanceProxyLocked()
	cands := make([]rankedCand, 0, len(p.keys))
	for i, k := range p.keys {
		if !k.available(now) {
			continue
		}
		if c, ok := p.rankedCandidate(i, k, proxy, now); ok {
			cands = append(cands, c)
		}
	}
	if len(cands) == 0 {
		return p.pickWeightedLocked(now)
	}
	sort.SliceStable(cands, func(i, j int) bool {
		return rankedBefore(p.strategy, cands[i], cands[j])
	})
	k := p.keys[cands[0].idx]
	return &Key{ID: k.id, Value: k.value}
}

// rankedCandidate 单成员策略判据;缺失/陈旧档案不作排序键,交 weighted 兜底层。
func (p *Pool) rankedCandidate(i int, k *keyState, balanceProxy map[string]float64,
	now time.Time) (rankedCand, bool) {
	c := rankedCand{idx: i, order: i, eff: k.weight * emaRateFloor(k)}
	switch p.strategy {
	case StrategyLeastUsed:
		c.spend, _ = p.spent[k.id]
		_, ok := p.spent[k.id]
		return c, ok
	case StrategyRemaining:
		if v, ok := tightestRemaining(p.windows[k.id], now, defaultFreshness); ok {
			c.remaining = v
			return c, true
		}
		if remaining, ok := balanceProxy[k.id]; ok {
			c.remaining = remaining
			return c, true
		}
		return c, false
	case StrategySoonestReset:
		c.reset, _ = earliestFutureReset(p.windows[k.id], now, defaultFreshness)
		return c, !c.reset.IsZero()
	default:
		return c, false
	}
}

// rankedBefore 比较同一策略下的判据、EMA 有效权重与声明顺序决胜。
func rankedBefore(strategy Strategy, x, y rankedCand) bool {
	switch strategy {
	case StrategyLeastUsed:
		if x.spend != y.spend {
			return x.spend < y.spend
		}
	case StrategyRemaining:
		if x.remaining != y.remaining {
			return x.remaining > y.remaining
		}
	case StrategySoonestReset:
		if !x.reset.Equal(y.reset) {
			return x.reset.Before(y.reset)
		}
	}
	if x.eff != y.eff {
		return x.eff > y.eff
	}
	return x.order < y.order
}

// selectableWindow 只允许约束模型推理请求的共享额度参与通用择号与重置冷却。
// GLM mcp-monthly 是 MCP 工具额度,仅供总览展示,不约束模型额度。
func selectableWindow(kind string) bool { return kind != "mcp-monthly" }

// validWindow 档案有效性:观测在新鲜期内,且重置时刻未过——窗口已滚动而未再观测时
// 剩余百分比与重置时刻皆失义,视同无档案(与 soonest_reset 过期规则同源)。
func validWindow(w WindowObs, now time.Time, freshness time.Duration) bool {
	if w.ObservedAt.IsZero() || now.Sub(w.ObservedAt) > freshness {
		return false
	}
	return w.ResetAt.IsZero() || w.ResetAt.After(now)
}

// tightestRemaining 全账号共享窗口中的最紧窗口(剩余百分比最小);无有效档案返回 false。
func tightestRemaining(windows []WindowObs, now time.Time, freshness time.Duration) (float64, bool) {
	tight, ok := 0.0, false
	for _, w := range windows {
		if !selectableWindow(w.Kind) || !validWindow(w, now, freshness) {
			continue
		}
		if !ok || w.RemainingPercent < tight {
			tight, ok = w.RemainingPercent, true
		}
	}
	return tight, ok
}

// earliestFutureReset 有效档案中最早且晚于当前的重置时刻(证据冷却与 soonest_reset
// 共用判据);仅百分比档案(ResetAt 缺失)不构成重置证据。
func earliestFutureReset(windows []WindowObs, now time.Time, freshness time.Duration) (time.Time, bool) {
	earliest, ok := time.Time{}, false
	for _, w := range windows {
		if !selectableWindow(w.Kind) || !validWindow(w, now, freshness) || w.ResetAt.IsZero() || !w.ResetAt.After(now) {
			continue
		}
		if !ok || w.ResetAt.Before(earliest) {
			earliest, ok = w.ResetAt, true
		}
	}
	return earliest, ok
}

// balanceProxyLocked remaining 的余额代理:渠道内持余额成员币种一致时以 余额÷渠道最大
// 观测余额 为代理剩余度;混杂或无正余额视同无数据(全部回落权重,与 cliff 判定同纪律)。
func (p *Pool) balanceProxyLocked() map[string]float64 {
	if len(p.balances) == 0 {
		return nil
	}
	cur := ""
	for _, b := range p.balances {
		if cur == "" {
			cur = b.currency
		} else if b.currency != cur {
			return nil
		}
	}
	max := 0.0
	for _, b := range p.balances {
		if float64(b.credits) > max {
			max = float64(b.credits)
		}
	}
	if max <= 0 {
		return nil
	}
	out := make(map[string]float64, len(p.balances))
	for id, b := range p.balances {
		out[id] = float64(b.credits) / max
	}
	return out
}

// enterEvidenceRateCooldownLocked 订阅 429 证据冷却:claude-oauth 渠道、无 Retry-After
// (调用方已判)、池内持该成员未过期窗口重置证据 → 冷却至证据窗口中最早到期且晚于当前
// 的重置时刻(允许超 30min 阶梯上限;持久化沿用 ≥5min 规则,重启经 rate 桶行恢复)。
// 返回是否采用证据;未采用时调用方走既有指数阶梯。只改池的跨请求记忆,与欠费桶先例同构,
// 错误分类/换道判定已在此前走完,零扰动。
func (p *Pool) enterEvidenceRateCooldownLocked(st *keyState, now time.Time) bool {
	def, ok := quotakind.Lookup(p.quotaKind)
	if !ok || !def.SubscriptionCooldown {
		return false
	}
	reset, ok := earliestFutureReset(p.windows[st.id], now, defaultFreshness)
	if !ok {
		return false
	}
	if reset.After(st.untilRate) {
		st.untilRate = reset
	}
	return true
}

// FreshnessDefault 窗口档案新鲜期缺省(评估间隔 2 倍);管理面陈旧态与池侧判定同源常量。
const FreshnessDefault = defaultFreshness

// ValidWindow 档案有效性判定(管理面陈旧态与池侧排序同一判据,不得两处各判):
// 观测在新鲜期内且重置时刻未过(仅百分比档案恒有效至新鲜期止)。
func ValidWindow(w WindowObs, now time.Time) bool {
	return validWindow(w, now, FreshnessDefault)
}
