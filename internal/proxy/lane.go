// 非 chat 推理 lane(embeddings/images/multimodal)的共性控制:
// 首 token 前预算、key 池耗尽分级、半开名额的安全释放。
package proxy

import (
	"fmt"
	"net/http"
	"time"

	"github.com/solvela/muniu/internal/adapter"
	"github.com/solvela/muniu/internal/config"
	"github.com/solvela/muniu/internal/failover"
	"github.com/solvela/muniu/internal/keypool"
	"github.com/solvela/muniu/internal/protocol"
)

// laneSpec 非 chat lane 候选循环的差异面:lane 名文案、计量/透传挂钩、
// Decide=ActionReturn 终结信封与候选耗尽文案。
type laneSpec struct {
	label         string // oauth 跳过日志与 oauth 唯一跳因信封中的 lane 名(如 "embeddings lane")
	allFailedMsg  string // all_candidates_failed 信封文案主体
	lastErrDetail bool   // 耗尽文案是否携带 "(最后错误: ...)" 尾串
	// attempt 单候选上游调用
	attempt func(cand failover.Candidate, key *keypool.Key, m *meterState) (bool, failover.ErrorClass)
	// afterAttempt 尝试后的计量/透传挂钩;返回非 nil 记为最后上游响应,耗尽出口原样透传
	afterAttempt func(cand failover.Candidate, m *meterState) *meterState
	// onReturn Decide=ActionReturn 时(已确认未提交)的终结信封
	onReturn func(tw *trackWriter, r *http.Request, class failover.ErrorClass, m *meterState)
}

// toFailoverCandidates 候选配置转 failover 迭代输入。
func toFailoverCandidates(cands []config.Candidate) []failover.Candidate {
	fcs := make([]failover.Candidate, len(cands))
	for i, c := range cands {
		fcs[i] = failover.Candidate{Provider: c.Provider, Model: c.Model, Priority: c.Priority, Weight: c.Weight}
	}
	return fcs
}

// runLaneCandidates 三份非 chat lane 候选循环的统一骨架:候选迭代、oauth 收窄、取 key、
// 首 token 前预算、半开名额、尝试与重试判定全部同序;lane 差异由 laneSpec 承载。
// 新增 lane 只写 laneSpec,不得再复制本循环。
//
//nolint:cyclop,funlen // 候选顺序状态机:跳过/取 key/预算/重试出口必须保持显式
func (p *Proxy) runLaneCandidates(tw *trackWriter, r *http.Request, topo *topologySnapshot,
	fcs []failover.Candidate, spec *laneSpec) {
	iter := failover.NewIterator(fcs, p.randIntn)
	st := p.newLaneAttemptState()
	var lastUpstream *meterState
	var pending *failover.Candidate
	for {
		var cand failover.Candidate
		if pending != nil {
			cand, pending = *pending, nil
		} else {
			next, ok := iter.Next()
			if !ok {
				p.finishLaneExhausted(tw, r, st, lastUpstream, spec)
				return
			}
			cand = next
		}
		if topo.authModes[cand.Provider] == adapter.AuthOAuth {
			st.oauthSkipped = true
			p.logger.Warn("oauth 渠道不支持 "+spec.label+",跳过候选",
				"request_id", loggingRequestID(r.Context()), "provider", cand.Provider)
			continue
		}
		pool := topo.pools[cand.Provider]
		key := pool.Pick(time.Now())
		if key == nil {
			st.pool.note(pool.Availability(time.Now()))
			p.logger.Warn("provider key 池不可用,跳过候选",
				"request_id", loggingRequestID(r.Context()), "provider", cand.Provider)
			continue
		}
		if p.laneBudgetExhausted(st) {
			p.finishLaneBudgetExhausted(tw, r, st)
			return
		}
		releaseTrial, admitted := p.laneAdmitted(cand.Provider)
		if !admitted {
			continue
		}
		p.runLaneAttemptHook(cand.Provider)
		st.attempts++
		m := &meterState{start: time.Now(), status: "ok", deadline: st.deadline, upstreamKeyID: key.ID}
		_, class := p.runLaneAttempt(cand.Provider, pool, key, m, releaseTrial, func() (bool, failover.ErrorClass) {
			return spec.attempt(cand, key, m)
		})
		if spec.afterAttempt != nil {
			if tracked := spec.afterAttempt(cand, m); tracked != nil {
				lastUpstream = tracked
			}
		}
		if stop, next := p.laneFailureExit(tw, r, class, m, spec); stop {
			return
		} else if next {
			if shouldRetrySameProviderKey(tw.committed, class, m) {
				st.last = class
				pending = &cand
				continue
			}
			st.last = class
		}
	}
}

// laneFailureExit 非成功出口：next=true 换道继续，否则请求终结；ActionReturn 按 lane 差异写信封。
func (p *Proxy) laneFailureExit(tw *trackWriter, r *http.Request, class failover.ErrorClass,
	m *meterState, spec *laneSpec) (stop, next bool) {
	if class == "" || tw.committed {
		return true, false
	}
	switch failover.Decide(class, false, false) {
	case failover.ActionNextCandidate:
		return false, true
	case failover.ActionReturn:
		spec.onReturn(tw, r, class, m)
	}
	return true, false
}

// returnClassEnvelope 默认 ActionReturn 信封:按错误分级回写上游错误码与消息。
func (p *Proxy) returnClassEnvelope(tw *trackWriter, r *http.Request, class failover.ErrorClass, m *meterState) {
	p.writeError(tw, r, classToType(class), string(class), m.upstreamMsg)
}

// finishLaneExhausted 候选耗尽统一出口：最后上游响应原样透传(multimodal)优先，
// 其次池耗尽按 429/503 分级、oauth 唯一跳因显式信封、通用 all_candidates_failed。
func (p *Proxy) finishLaneExhausted(tw *trackWriter, r *http.Request, st *laneAttemptState,
	lastUpstream *meterState, spec *laneSpec) {
	if tw.committed {
		return
	}
	if lastUpstream != nil {
		writeUpstreamResponse(tw, lastUpstream.upstreamStatus, lastUpstream.upstreamHeaders, lastUpstream.upstreamBody)
		return
	}
	if p.finishLanePoolExhausted(tw, r, st) {
		return
	}
	if st.oauthSkipped && st.last == "" && !st.pool.skipped {
		p.writeError(tw, r, protocol.TypeBadRequest, oauthLaneUnsupportedCode,
			"该别名的候选均为 OAuth 订阅渠道,不支持 "+spec.label+",请为别名配置非 oauth 候选")
		return
	}
	msg := spec.allFailedMsg
	if spec.lastErrDetail {
		msg += "(最后错误: " + string(st.last) + ")"
	}
	p.writeError(tw, r, classToType(st.last), "all_candidates_failed", msg)
}

// poolSkipTracker 候选循环的池跳过聚合:池级可用性只读采样,耗尽出口据此分级。
type poolSkipTracker struct {
	skipped  bool      // 至少一个候选因池不可用被跳过
	seen     bool      // 已合并至少一个池的可用性
	allRate  bool      // 全部池不可用原因均为限频/欠费计时(无禁用/5xx)
	earliest time.Time // 池内最早恢复时刻
}

func (t *poolSkipTracker) note(av keypool.PoolAvailability) {
	t.skipped = true
	if !t.seen {
		t.allRate = true
	}
	if !t.seen || (av.Earliest.IsZero() || (!t.earliest.IsZero() && av.Earliest.Before(t.earliest))) {
		t.earliest = av.Earliest
	}
	t.allRate = t.allRate && av.AllRateLimited
	t.seen = true
}

// laneAttemptState 非 chat 推理 lane 的跨候选状态。
type laneAttemptState struct {
	deadline     time.Time
	attempts     int // 真实上游尝试数(跳过不计)
	last         failover.ErrorClass
	oauthSkipped bool
	pool         poolSkipTracker
}

// newLaneAttemptState 建立请求级预算;零值截止表示不限。
func (p *Proxy) newLaneAttemptState() *laneAttemptState {
	st := &laneAttemptState{}
	if d := p.timeouts.FailoverDeadline; d > 0 {
		st.deadline = time.Now().Add(d)
	}
	return st
}

func (p *Proxy) runLaneAttemptHook(provider string) {
	if p.laneAttemptHook != nil {
		p.laneAttemptHook(provider)
	}
}

// laneBudgetExhausted 首 token 前阶段预算是否已用尽。
func (p *Proxy) laneBudgetExhausted(st *laneAttemptState) bool {
	if !st.deadline.IsZero() && !time.Now().Before(st.deadline) {
		return true
	}
	return p.timeouts.MaxAttempts > 0 && st.attempts >= p.timeouts.MaxAttempts
}

// finishLaneBudgetExhausted 预算命中:不再发起上游调用,给 504 自解释信封。
func (p *Proxy) finishLaneBudgetExhausted(tw *trackWriter, r *http.Request, st *laneAttemptState) {
	if tw.committed {
		return
	}
	p.writeError(tw, r, protocol.TypeTimeout, "failover_budget_exhausted",
		fmt.Sprintf("首 token 前换道预算已用尽(尝试 %d 次,最后错误: %s)", st.attempts, st.last))
}

// finishLanePoolExhausted 全候选仅因 key 池不可用而跳过时按限频/不可用分级;返回是否已写响应。
func (p *Proxy) finishLanePoolExhausted(tw *trackWriter, r *http.Request, st *laneAttemptState) bool {
	if !st.pool.skipped || st.last != "" || st.oauthSkipped {
		return false
	}
	return p.writePoolExhausted(tw, r, st.pool.earliest, st.pool.allRate)
}

// writePoolExhausted key 池耗尽信封(chat 与 lane 共用文案):按全限频/一般不可用分级。
func (p *Proxy) writePoolExhausted(tw *trackWriter, r *http.Request, earliest time.Time, allRate bool) bool {
	setPoolRetryAfter(tw, earliest)
	if allRate {
		p.writeError(tw, r, protocol.TypeRateLimited, "keypool_rate_limited",
			"该别名的 key 均在限频/欠费冷却中,请按 Retry-After 稍后重试")
		return true
	}
	p.writeError(tw, r, protocol.TypeUnavailable, "keypool_exhausted",
		"该别名的 key 均不可用(冷却或禁用),请稍后重试")
	return true
}

// shouldRetrySameProviderKey key 级硬错误且未提交时,换同 provider 下一把 key。
func shouldRetrySameProviderKey(committed bool, class failover.ErrorClass, m *meterState) bool {
	return !committed && (failover.RetrySameProvider(class) || m.creditEvidence) &&
		failover.Decide(class, m.firstSet, m.stream) == failover.ActionNextCandidate
}

// runAttemptWithRelease attempt 的 panic 安全释放:a panic 时 defer 先于 server.Recover 回卷执行,
// 半开名额不会因单次尝试崩溃而永久泄漏。
func runAttemptWithRelease(release func(), fn func() (bool, failover.ErrorClass)) (bool, failover.ErrorClass) {
	if release != nil {
		defer release()
	}
	return fn()
}

func (p *Proxy) runLaneAttempt(
	provider string,
	pool *keypool.Pool,
	key *keypool.Key,
	m *meterState,
	releaseTrial func(),
	attempt func() (bool, failover.ErrorClass),
) (bool, failover.ErrorClass) {
	handled, class := runAttemptWithRelease(releaseTrial, attempt)
	p.healthLaneOutcome(provider, class)
	if pool != nil {
		p.reportKeyOutcome(pool, key, class, handled, m)
	}
	return handled, class
}
