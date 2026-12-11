// 额度观测与策略投影装配(ADR-0029):quota 源声明驱动的评估循环、观测入池回调、
// 策略投影(least_used 归因消耗 / remaining 余额代理)周期刷新。未声明渠道零查询/零落库;
// 源与策略随当前拓扑热替换,池引用经 proxyRef 回调时刻解析,新池即得对应 kind 档案与投影。
package main

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"sync/atomic"
	"time"

	"github.com/solvela/muniu/internal/config"
	"github.com/solvela/muniu/internal/keypool"
	"github.com/solvela/muniu/internal/proxy"
	"github.com/solvela/muniu/internal/quota"
	"github.com/solvela/muniu/internal/store"
)

// projectionRefreshInterval 策略投影刷新周期:5min 与冷却持久化阈值同量级,
// 双查询(归因聚合/余额快照)每渠道各一条 SQL,开销可忽略。
const projectionRefreshInterval = 5 * time.Minute

// newQuotaService 额度观测评估循环装配:启动时校验配置源并 fail-fast 缺少的 AK/SK;
// 运行时 binding 每轮从 proxy 当前拓扑与池快照生成,故 SIGHUP/控制面热替换新增/删除
// 渠道与 key 即时生效。无额度声明时 Sources 为空,循环不发上游请求/不落库。
func newQuotaService(cfg *config.Config, db *sql.DB,
	logger *slog.Logger, proxyRef func() *proxy.Proxy) (*quota.Service, error) {
	for _, provider := range cfg.Providers {
		if err := validateQuotaProvider(provider); err != nil {
			return nil, err
		}
	}
	svc := quota.NewService(quota.Options{
		DB: db, Logger: logger,
		// 缺省 1h 评估间隔 / 10s 单查超时(ADR-0029 设计值;无全局配置段,风控面
		// 由「频率缺省 1h + 声明制可关」兜底)
		Interval: time.Hour, PollTimeout: 10 * time.Second,
		Sources: quotaSources(proxyRef, logger), PoolSink: quotaPoolSink(proxyRef, logger),
	})
	logger.Info("额度观测已启用")
	return svc, nil
}

// validateQuotaProvider 对静态声明做启动期凭据/构造预检;动态快照每次 binding 再校验。
func validateQuotaProvider(p config.Provider) error {
	if p.Quota == nil || p.Quota.Kind == "" || p.Quota.Kind == config.QuotaKindNone ||
		p.Quota.Kind == config.QuotaKindClaudeOAuth {
		return nil
	}
	cfg, err := quotaSourceConfig(p)
	if err != nil {
		return err
	}
	if _, err = quota.For(p.Quota.Kind, cfg, nil); err != nil {
		return fmt.Errorf("provider %s: %w", p.Name, err)
	}
	return nil
}

// quotaSourceConfig 额度源凭据/基本配置(明文只存在内存);火山 AK/SK 缺席则 fail-fast。
func quotaSourceConfig(p config.Provider) (quota.SourceConfig, error) {
	cfg := quota.SourceConfig{BaseURL: p.BaseURL}
	if p.Quota != nil && p.Quota.Kind == config.QuotaKindVolcArk {
		cfg.AccessKey = os.Getenv(p.Quota.AccessKeyEnv)
		cfg.SecretKey = os.Getenv(p.Quota.SecretKeyEnv)
		if cfg.AccessKey == "" || cfg.SecretKey == "" {
			return quota.SourceConfig{}, fmt.Errorf("渠道 %s 的额度凭证环境变量未设置(%s/%s)",
				p.Name, p.Quota.AccessKeyEnv, p.Quota.SecretKeyEnv)
		}
	}
	return cfg, nil
}

// quotaSources 运行期按拓扑快照映射额度绑定(控制面热替换新增/删除渠道/key 即时生效)。
func quotaSources(proxyRef func() *proxy.Proxy, logger *slog.Logger) func() map[string]quota.ChannelBinding {
	return func() map[string]quota.ChannelBinding {
		px := proxyRef()
		if px == nil {
			return map[string]quota.ChannelBinding{}
		}
		providers, pools, clients, revisions := px.TopologyWithClients()
		out := make(map[string]quota.ChannelBinding)
		for _, p := range providers {
			if p.Quota != nil && p.Quota.Kind == config.QuotaKindClaudeOAuth {
				// 被动源注册其当前 kind,让后台档案队列在持久化前能淘汰热替换的旧事件。
				out[p.Name] = quota.ChannelBinding{Kind: p.Quota.Kind, Revision: revisions[p.Name]}
				continue
			}
			pool := pools[p.Name]
			if pool == nil {
				continue
			}
			binding, ok := quotaBinding(logger, p, pool, clients[p.Name], revisions[p.Name])
			if ok {
				out[p.Name] = binding
			}
		}
		return out
	}
}

// quotaBinding 从当前 provider 与池快照构造单渠道查询绑定。
func quotaBinding(logger *slog.Logger, p config.Provider, pool *keypool.Pool,
	client *http.Client, topologyRevision string) (quota.ChannelBinding, bool) {
	if p.Quota == nil || p.Quota.Kind == "" || p.Quota.Kind == config.QuotaKindNone ||
		p.Quota.Kind == config.QuotaKindClaudeOAuth {
		return quota.ChannelBinding{}, false
	}
	cfg, err := quotaSourceConfig(p)
	if err != nil {
		logger.Warn("额度查询器凭据不可用,本轮跳过", "provider", p.Name, "error_detail", err.Error())
		return quota.ChannelBinding{}, false
	}
	q, err := quota.For(p.Quota.Kind, cfg, client)
	if err != nil || q == nil {
		logger.Warn("额度查询器构造失败,本轮跳过", "provider", p.Name, "error_detail", err)
		return quota.ChannelBinding{}, false
	}
	b := quota.ChannelBinding{Kind: p.Quota.Kind, Querier: q,
		AccountLevel: p.Quota.Kind == config.QuotaKindVolcArk}
	if quota.IsBearerKind(p.Quota.Kind) {
		b.Keys = activeQuotaKeys(pool)
	}
	b.Revision = quotaBindingRevision(p, cfg, b.Keys, topologyRevision)
	return b, true
}

// activeQuotaKeys 逐 key 查询时只暴露当前有效成员的凭据快照。
func activeQuotaKeys(pool *keypool.Pool) []quota.ChannelKey {
	keys := pool.Snapshot()
	out := make([]quota.ChannelKey, 0, len(keys))
	for _, key := range keys {
		if !key.Disabled {
			out = append(out, quota.ChannelKey{ID: key.ID, Value: key.Value})
		}
	}
	return out
}

// quotaBindingRevision 哈希端点/出站代理/凭据与成员集合,不保存或记录任何密钥明文。
func quotaBindingRevision(p config.Provider, cfg quota.SourceConfig, keys []quota.ChannelKey,
	topologyRevision string) string {
	h := sha256.New()
	values := []string{
		topologyRevision, p.Name, p.Quota.Kind, p.BaseURL,
		p.ProxyURL, cfg.AccessKey, cfg.SecretKey,
	}
	for _, value := range values {
		_, _ = fmt.Fprintf(h, "%d:", len(value))
		_, _ = io.WriteString(h, value)
	}
	for _, key := range keys {
		_, _ = fmt.Fprintf(h, "%d:", len(key.ID))
		_, _ = io.WriteString(h, key.ID)
		_, _ = fmt.Fprintf(h, "%d:", len(key.Value))
		_, _ = io.WriteString(h, key.Value)
	}
	return hex.EncodeToString(h.Sum(nil))
}

// quotaPoolSink 观测入池回调:拓扑与代理 client 从同一快照读取;来源指纹不匹配时
// 丢弃旧查询结果,不把旧 endpoint/凭据的额度写到新池。
func quotaPoolSink(proxyRef func() *proxy.Proxy, logger *slog.Logger) func(
	provider, sourceKind, revision, keyID string, windows []quota.Window,
) {
	return func(provider, sourceKind, revision, keyID string, windows []quota.Window) {
		pool, ok := quotaPoolForBinding(proxyRef(), logger, provider, sourceKind, revision)
		if !ok {
			return
		}
		now := time.Now()
		obs := make([]keypool.WindowObs, 0, len(windows))
		for _, w := range windows {
			obs = append(obs, keypool.WindowObs{
				Kind: w.Kind, RemainingPercent: w.RemainingPercent,
				ResetAt: w.ResetAt, ObservedAt: now, Source: keypool.SourceActive,
			})
		}
		pool.RecordWindows(keyID, obs)
	}
}

// quotaPoolForBinding 从单一拓扑快照核对 provider/source/revision 并返回池。
func quotaPoolForBinding(px *proxy.Proxy, logger *slog.Logger, provider, sourceKind,
	revision string) (*keypool.Pool, bool) {
	if px == nil {
		return nil, false
	}
	providers, pools, clients, revisions := px.TopologyWithClients()
	for _, p := range providers {
		if p.Name != provider || p.Quota == nil || p.Quota.Kind != sourceKind {
			continue
		}
		pool := pools[provider]
		if pool == nil {
			return nil, false
		}
		binding, ok := quotaBinding(logger, p, pool, clients[provider], revisions[provider])
		return pool, ok && binding.Revision == revision
	}
	return nil, false
}

// quotaPoolForCurrentSource 查询当前拓扑的额度源 kind 与结构指纹(被动捕获用)。
func quotaPoolForCurrentSource(px *proxy.Proxy, provider, sourceKind, revision string) *keypool.Pool {
	kind, currentRevision, pool, ok := px.QuotaSource(provider)
	if !ok || kind != sourceKind || currentRevision != revision {
		return nil
	}
	return pool
}

// newStrategyProjectionLoop 策略投影刷新:每周期从当前拓扑读取 least_used/remaining
// 声明并刷新归因消耗与余额投影;控制面热替换策略动态生效。无声明策略时每轮只读内存
// 快照,零 SQL/上游请求。
func newStrategyProjectionLoop(ctx context.Context, db *sql.DB, settlement string,
	logger *slog.Logger, proxyRef func() *proxy.Proxy) {
	go func() {
		t := time.NewTicker(projectionRefreshInterval)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				refreshStrategyProxies(ctx, db, settlement, logger, proxyRef)
			}
		}
	}()
}

// refreshStrategyProxies 单轮投影刷新:池引用时刻解析;store 为真相源,池侧只投影。
func refreshStrategyProxies(ctx context.Context, db *sql.DB, settlement string,
	logger *slog.Logger, proxyRef func() *proxy.Proxy) {
	px := proxyRef()
	if px == nil {
		return
	}
	providers, pools := px.Topology()
	for _, provider := range providers {
		pool := pools[provider.Name]
		if pool == nil {
			continue
		}
		switch provider.KeyStrategy {
		case config.KeyStrategyLeastUsed:
			refreshMemberSpend(ctx, db, logger, provider.Name, pool)
		case config.KeyStrategyRemaining:
			refreshMemberBalances(ctx, db, settlement, logger, provider.Name, pool)
		}
	}
}

// refreshMemberSpend 刷新 least_used 的逐成员已结算消耗投影;查询成功后原子替换快照。
func refreshMemberSpend(ctx context.Context, db *sql.DB, logger *slog.Logger,
	provider string, pool *keypool.Pool) {
	spend, err := store.MemberSpend(ctx, db, provider)
	if err != nil {
		logger.Warn("归因投影刷新失败", "provider", provider, "error_detail", err.Error())
		return // 读取失败保留现有投影,不把数据源故障伪装成空消耗
	}
	pool.ReplaceMemberSpends(spend)
}

// refreshMemberBalances 刷新 remaining 的逐 key 有效余额代理;所有行计算完再一次提交,
// 防止并发 Pick 看到部分成员新值、部分成员旧值。
func refreshMemberBalances(ctx context.Context, db *sql.DB, settlement string,
	logger *slog.Logger, provider string, pool *keypool.Pool) {
	snapshots, err := store.ListBalanceSnapshots(ctx, db, provider)
	if err != nil {
		logger.Warn("余额投影刷新失败", "provider", provider, "error_detail", err.Error())
		return
	}
	balances := map[string]keypool.MemberBalanceProjection{}
	for _, snapshot := range snapshots {
		if snapshot.KeyID == store.AccountKeyID || snapshot.BalanceCredits == nil {
			continue
		}
		credits, err := effectiveQuotaBalance(ctx, db, settlement, provider, snapshot)
		if err != nil {
			logger.Warn("逐 key 余额衰减读取失败", "provider", provider,
				"member_id", snapshot.KeyID, "error_detail", err.Error())
			return // 保留完整旧投影,避免提交半份快照
		}
		balances[snapshot.KeyID] = keypool.MemberBalanceProjection{Credits: credits, Currency: snapshot.Currency}
	}
	pool.ReplaceMemberBalances(balances)
}

// quotaWindowRecords 存储档案行 → 池恢复记录(装配层转换,store 不 import keypool)。
func quotaWindowRecords(rows []store.MemberQuotaRow) []keypool.WindowRecord {
	out := make([]keypool.WindowRecord, 0, len(rows))
	for _, r := range rows {
		out = append(out, keypool.WindowRecord{
			KeyID: r.MemberID,
			WindowObs: keypool.WindowObs{
				Kind:             r.WindowKind,
				RemainingPercent: float64(r.RemainingMilli) / 1000,
				ResetAt:          r.ResetAt,
				ObservedAt:       r.ObservedAt,
				Source:           r.Source,
			},
		})
	}
	return out
}

// quotaKeepSet 档案孤儿对账保留集:池成员全量;volc-ark 渠道额外保留账户哨兵行。
func providerQuotaKind(prov config.Provider) string {
	if prov.Quota == nil || prov.Quota.Kind == config.QuotaKindNone {
		return ""
	}
	return prov.Quota.Kind
}

// quotaKeepSet 档案孤儿对账保留集:池成员全量;volc-ark 渠道额外保留账户哨兵行。
func quotaKeepSet(pool *keypool.Pool, prov config.Provider) map[string]bool {
	keep := map[string]bool{}
	for _, id := range pool.KeyIDs() {
		keep[id] = true
	}
	if prov.Quota != nil && prov.Quota.Kind == config.QuotaKindVolcArk {
		keep[store.AccountQuotaMemberID] = true
	}
	return keep
}

// quotaHeaderObserver 被动捕获观察者(装配边界):proxy 回传 claude-oauth 渠道 2xx 的
// 原始响应头,此处解析并立即更新当前池,再非阻塞投递后台持久化;头缺失/解析失败零覆写,
// 观测零冷却零禁用。sourceKind 校验阻止拓扑热替换后的旧响应污染新额度源。
func quotaHeaderObserver(holder *atomic.Pointer[proxy.Proxy],
	serviceHolder *atomic.Pointer[quota.Service], logger *slog.Logger,
) func(provider, sourceKind, revision, keyID string, header http.Header) {
	return func(provider, sourceKind, revision, keyID string, header http.Header) {
		windows := quota.ParseUnifiedHeaders(header)
		if len(windows) == 0 {
			return
		}
		px := holder.Load()
		pool := quotaPoolForCurrentSource(px, provider, sourceKind, revision)
		if pool == nil {
			return
		}
		now := time.Now()
		obs := make([]keypool.WindowObs, 0, len(windows))
		for _, w := range windows {
			obs = append(obs, keypool.WindowObs{
				Kind: w.Kind, RemainingPercent: w.RemainingPercent,
				ResetAt: w.ResetAt, ObservedAt: now, Source: keypool.SourcePassive,
			})
		}
		pool.RecordWindows(keyID, obs)
		if svc := serviceHolder.Load(); svc != nil {
			svc.ObservePassive(provider, sourceKind, revision, keyID, windows, now)
		} else if logger != nil {
			logger.Warn("被动额度服务尚未装配,本次档案未持久化", "provider", provider, "member_id", keyID)
		}
	}
}

// newQuotaRuntime 装配 proxy 与额度服务之间的双向回调句柄;onReady 在 proxy 快照建立
// 后、健康探针启动前发布引用并启动额度循环,确保首轮 Sources 读取有效 topology。
func newQuotaRuntime(ctx context.Context, cfg *config.Config, db *sql.DB, logger *slog.Logger) (
	func(provider, sourceKind, revision, keyID string, header http.Header),
	func(*proxy.Proxy), error,
) {
	var proxyHolder atomic.Pointer[proxy.Proxy]
	var serviceHolder atomic.Pointer[quota.Service]
	svc, err := newQuotaService(cfg, db, logger, func() *proxy.Proxy { return proxyHolder.Load() })
	if err != nil {
		return nil, nil, err
	}
	if svc != nil {
		serviceHolder.Store(svc)
	}
	headerObserver := quotaHeaderObserver(&proxyHolder, &serviceHolder, logger)
	ready := func(px *proxy.Proxy) {
		proxyHolder.Store(px)
		if svc != nil {
			svc.Start(ctx)
		}
	}
	return headerObserver, ready, nil
}
