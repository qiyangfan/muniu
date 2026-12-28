// 评估循环(与 balance Service 同族):启动即评一轮 → 间隔评估 → 手动 Refresh 合流
// (同一评估函数)。缺省间隔 1h、单查超时 10s(沿 balance 缺省);查询失败留痕递增
// 渠道失败计数,不驱动任何冷却迁移(池状态零接触)。观测落库(member_quotas)并经
// PoolSink 入池;账户级源落 __account__ 哨兵行、不调用 PoolSink。
package quota

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/solvela/muniu/internal/obskit"
	"github.com/solvela/muniu/internal/store"
)

// ChannelKey 逐 key 源的池成员(key ID 与凭据)。
type ChannelKey struct {
	ID    string
	Value string
}

// ChannelBinding 单渠道额度源绑定(装配层构建)。
type ChannelBinding struct {
	Kind         string
	Revision     string // 拓扑/凭据快照指纹;查询完成后用于丢弃旧拓扑结果
	Querier      Querier
	AccountLevel bool         // true = 账户级源(单查并落 __account__ 哨兵);false = 逐 key
	Keys         []ChannelKey // 逐 key 源全量成员;账户级源为空(单查)
}

// Options 服务参数;Interval/PollTimeout 零值取缺省(1h/10s)。
type Options struct {
	DB          *sql.DB
	Logger      *slog.Logger
	Interval    time.Duration
	PollTimeout time.Duration
	Now         func() time.Time
	// Sources 渠道绑定表(装配层闭包,拓扑热替换时更新)。
	Sources func() map[string]ChannelBinding
	// PoolSink 观测入池回调(装配层转 keypool.RecordWindows);nil = 只落库不入池。
	// 账户级哨兵行在 evalAccount 内被拦下,不会进入本回调。
	PoolSink func(provider, sourceKind, revision, keyID string, windows []Window)
}

// Service 额度评估服务,进程内单例。
type Service struct {
	opts Options
	log  *slog.Logger

	lifecycleMu sync.Mutex
	started     bool
	closed      bool
	cancel      context.CancelFunc

	failMu     sync.Mutex
	failCounts map[string]int64 // provider+member 的连续失败计数(成功仅清该成员)
	passive    chan PassiveObservation
	wg         sync.WaitGroup // Start 启动的 poll/被动落库 goroutine
}

// PassiveObservation OAuth 响应头捕获的窗口档案事实;在 proxy 热路径非阻塞入队,
// 后台持久化,避免 SQLite 写入延迟推理响应。
type PassiveObservation struct {
	Provider   string
	SourceKind string
	Revision   string
	MemberID   string
	Windows    []Window
	ObservedAt time.Time
}

// NewService 构造服务(不启动循环,Start 显式启动)。
func NewService(opts Options) *Service {
	if opts.Interval <= 0 {
		opts.Interval = time.Hour
	}
	if opts.PollTimeout <= 0 {
		opts.PollTimeout = 10 * time.Second
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	log := opts.Logger
	if log == nil {
		log = slog.Default()
	}
	return &Service{
		opts: opts, log: log, failCounts: map[string]int64{},
		passive: make(chan PassiveObservation, 256),
	}
}

// Start 启动评估循环:启动即评一轮,此后按间隔;并行启动被动档案持久化消费者。
func (s *Service) Start(ctx context.Context) {
	s.lifecycleMu.Lock()
	if s.started || s.closed {
		s.lifecycleMu.Unlock()
		return
	}
	runCtx, cancel := context.WithCancel(ctx)
	s.cancel = cancel
	s.started = true
	s.wg.Add(2)
	s.lifecycleMu.Unlock()
	go func() {
		defer s.wg.Done()
		s.persistPassive(runCtx)
	}()
	go func() {
		defer s.wg.Done()
		s.EvaluateAll(runCtx)
		t := time.NewTicker(s.opts.Interval)
		defer t.Stop()
		for {
			select {
			case <-runCtx.Done():
				return
			case <-t.C:
				s.EvaluateAll(runCtx)
			}
		}
	}()
}

// Close 停止评估和被动落库循环，并等待在途操作退出；可重复调用。
func (s *Service) Close() {
	s.lifecycleMu.Lock()
	if !s.closed {
		s.closed = true
		if s.cancel != nil {
			s.cancel()
		}
	}
	s.lifecycleMu.Unlock()
	s.wg.Wait()
}

// ObservePassive 非阻塞投递被动头捕获事实(响应热路径只做内存入队);队列满时留痕告警,
// 不回压推理请求,后续成功响应会再次更新该成员档案。
func (s *Service) ObservePassive(provider, sourceKind, revision, memberID string,
	windows []Window, observedAt time.Time) {
	if s == nil || len(windows) == 0 || s.opts.DB == nil {
		return
	}
	copyWindows := append([]Window(nil), windows...)
	obs := PassiveObservation{Provider: provider, SourceKind: sourceKind, Revision: revision,
		MemberID: memberID, Windows: copyWindows, ObservedAt: observedAt}
	select {
	case s.passive <- obs:
	default:
		s.log.Warn("被动额度档案队列已满,本次观测未持久化", "provider", provider, "member_id", memberID)
	}
}

// persistPassive 后台持久化 OAuth 响应头档案,不阻塞转发热路径。
func (s *Service) persistPassive(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case obs := <-s.passive:
			if !s.sourceKindCurrent(obs.Provider, obs.SourceKind, obs.Revision) {
				continue // 队列积压期间额度源已切换,不持久化旧拓扑事实
			}
			rows := storeRows(obs.MemberID, obs.SourceKind, obs.Windows, obs.ObservedAt, SourcePassive)
			if err := store.UpsertMemberQuotas(ctx, s.opts.DB, obs.Provider, obs.SourceKind, rows, obs.ObservedAt); err != nil {
				s.log.Error("被动窗口档案落库失败", "provider", obs.Provider,
					"member_id", obs.MemberID, "error_detail", err.Error())
			}
		}
	}
}

// EvaluateAll 全渠道评估(启动一轮/间隔触发共用)。
func (s *Service) EvaluateAll(ctx context.Context) {
	if s.opts.Sources == nil {
		return
	}
	for name := range s.opts.Sources() {
		s.EvalChannel(ctx, name)
	}
}

// RefreshChannel 手动单渠道刷新(与循环合流同一评估函数);评估失败只留痕,不返回错误。
func (s *Service) RefreshChannel(ctx context.Context, provider string) {
	s.EvalChannel(ctx, provider)
}

// EvalChannel 单渠道评估:逐 key(或账户级单查)查询 → 落库 → 入池回调;
// 失败留痕计数递增,零冷却零禁用(观测与调度正交)。
func (s *Service) EvalChannel(ctx context.Context, provider string) {
	if s.opts.Sources == nil || s.opts.DB == nil {
		return
	}
	binding, ok := s.opts.Sources()[provider]
	if !ok || binding.Querier == nil {
		return
	}
	now := s.opts.Now()

	if binding.AccountLevel { // 账户级源:单查落哨兵行
		qctx, cancel := context.WithTimeout(ctx, s.opts.PollTimeout)
		defer cancel()
		s.evalAccount(ctx, qctx, provider, binding, now)
		return
	}
	for _, k := range binding.Keys {
		// 单查超时按成员计:一个慢 key 不吞掉本渠道后续成员的 10s 查询窗口。
		qctx, cancel := context.WithTimeout(ctx, s.opts.PollTimeout)
		windows, err := binding.Querier.Query(qctx, k.Value)
		cancel()
		if !s.bindingCurrent(provider, binding) {
			return // 拓扑/凭据已热替换,旧 binding 结果与失败状态都不落库
		}
		if err != nil {
			s.recordFailure(provider, k.ID, err)
			continue
		}
		if len(windows) == 0 {
			s.recordFailure(provider, k.ID, obskit.NewError(obskit.ClassParse, "额度查询返回空窗口集"))
			continue
		}
		s.recordSuccess(provider, k.ID)
		s.persistAndSink(ctx, provider, binding.Kind, binding.Revision, k.ID, windows, now)
	}
}

// sourceKindCurrent 被动持久化队列消费时核对当前拓扑 kind,淘汰热替换前尚未落库的旧事件。
func (s *Service) sourceKindCurrent(provider, kind, revision string) bool {
	if s.opts.Sources == nil {
		return false
	}
	current, ok := s.opts.Sources()[provider]
	return ok && current.Kind == kind && current.Revision == revision
}

// bindingCurrent 查询结果提交前核对来源快照仍为当前拓扑;拓扑热替换后的迟到响应
// 不得污染新源档案或其失败计数。Revision 由装配层覆盖端点/代理/凭据/key 集变化。
func (s *Service) bindingCurrent(provider string, expected ChannelBinding) bool {
	if s.opts.Sources == nil {
		return false
	}
	current, ok := s.opts.Sources()[provider]
	return ok && current.Kind == expected.Kind && current.Revision == expected.Revision &&
		current.AccountLevel == expected.AccountLevel
}

// evalAccount 账户级评估:哨兵行落库,不回写池、不参与逐成员排序(总览与告警链消费;
// spec 场景「账户级观测零池副作用」)。
func (s *Service) evalAccount(ctx context.Context, qctx context.Context,
	provider string, binding ChannelBinding, now time.Time) {
	windows, err := binding.Querier.Query(qctx, "")
	if !s.bindingCurrent(provider, binding) {
		return
	}
	if err != nil {
		s.recordFailure(provider, store.AccountQuotaMemberID, err)
		return
	}
	if len(windows) == 0 {
		s.recordFailure(provider, store.AccountQuotaMemberID, obskit.NewError(obskit.ClassParse, "额度查询返回空窗口集"))
		return
	}
	s.recordSuccess(provider, store.AccountQuotaMemberID)
	rows := storeRows(store.AccountQuotaMemberID, binding.Kind, windows, now, SourceActive)
	if err := store.UpsertMemberQuotas(ctx, s.opts.DB, provider, binding.Kind, rows, now); err != nil {
		s.log.Error("账户级窗口档案落库失败", "provider", provider, "error_detail", err.Error())
	}
}

// persistAndSink 逐 key 观测:落库 + 入池回调(装配层转换 keypool.WindowObs)。
func (s *Service) persistAndSink(ctx context.Context, provider, sourceKind, revision, keyID string,
	windows []Window, now time.Time) {
	rows := storeRows(keyID, sourceKind, windows, now, SourceActive)
	if err := store.UpsertMemberQuotas(ctx, s.opts.DB, provider, sourceKind, rows, now); err != nil {
		s.log.Error("窗口档案落库失败", "provider", provider, "error_detail", err.Error())
	}
	if s.opts.PoolSink != nil {
		s.opts.PoolSink(provider, sourceKind, revision, keyID, windows)
	}
}

// storeRows 归一窗口 → 存储行(剩余度万分比,整数纪律;查询侧 Source 恒 active)。
func storeRows(memberID, sourceKind string, windows []Window, now time.Time, source string) []store.MemberQuotaRow {
	rows := make([]store.MemberQuotaRow, 0, len(windows))
	for _, w := range windows {
		milli := int64(w.RemainingPercent*1000 + 0.5)
		if milli < 0 {
			milli = 0
		}
		if milli > 100000 {
			milli = 100000
		}
		rows = append(rows, store.MemberQuotaRow{
			QuotaKind: sourceKind, MemberID: memberID, WindowKind: w.Kind, RemainingMilli: milli,
			ResetAt: w.ResetAt, ObservedAt: now, Source: source,
		})
	}
	return rows
}

// recordFailure 失败留痕:连续计数按 provider/member 递增 + 结构化日志;零池副作用。
// err 的归类经 *obskit.Error 信封(取数/签名包装点已定类),无信封兜底 upstream。
func (s *Service) recordFailure(provider, memberID string, err error) {
	key := failureKey(provider, memberID)
	s.failMu.Lock()
	s.failCounts[key]++
	count := s.failCounts[key]
	s.failMu.Unlock()
	class := obskit.ClassUpstream
	var oe *obskit.Error
	if errors.As(err, &oe) {
		class = oe.Class
	}
	s.log.Warn("额度源查询失败(留痕,不冷却)",
		"provider", provider, "member_id", memberID,
		"error_class", class, "consecutive_failures", count, "error_detail", err.Error())
}

// recordSuccess 成功只清零该成员连续失败计数,其他成员状态不受影响。
func (s *Service) recordSuccess(provider, memberID string) {
	s.failMu.Lock()
	defer s.failMu.Unlock()
	delete(s.failCounts, failureKey(provider, memberID))
}

func failureKey(provider, memberID string) string { return provider + "\x00" + memberID }

// FailCount 连续失败计数(观测/测试用):仅 provider 时返回渠道所有成员计数之和;
// 传 memberID 时返回单成员计数。
func (s *Service) FailCount(provider string, memberID ...string) int64 {
	s.failMu.Lock()
	defer s.failMu.Unlock()
	if len(memberID) > 0 {
		return s.failCounts[failureKey(provider, memberID[0])]
	}
	prefix := failureKey(provider, "")
	var total int64
	for k, n := range s.failCounts {
		if strings.HasPrefix(k, prefix) {
			total += n
		}
	}
	return total
}
