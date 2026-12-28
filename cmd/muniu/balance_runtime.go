package main

import (
	"context"
	"database/sql"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/solvela/muniu/internal/alerting"
	"github.com/solvela/muniu/internal/balance"
	"github.com/solvela/muniu/internal/config"
	"github.com/solvela/muniu/internal/keypool"
	"github.com/solvela/muniu/internal/metering"
	"github.com/solvela/muniu/internal/proxy"
	"github.com/solvela/muniu/internal/store"
)

// newBalanceService 构造并启动余额观测；未声明任何余额源时返回 nil。
//
// 凭证解析与查询器构造一次性完成于装配期（缺凭证启动即失败，与 key env 同纪律）；
// 运行期经拓扑快照动态映射 key（热替换感知），余额查询不触 Pick/Report。
func newBalanceService(ctx context.Context, cfg *config.Config, db *sql.DB,
	alerts *alerting.Notifier, logger *slog.Logger,
	proxyRef func() *proxy.Proxy, settlement string, outboundClients *outboundClientRegistry) (*balance.Service, error) {
	if cfg.Balance.Enabled != nil && !*cfg.Balance.Enabled {
		return nil, nil
	}
	base, err := balanceBindings(cfg, outboundClients)
	if err != nil {
		return nil, err
	}
	if len(base) == 0 {
		return nil, nil
	}
	svc := balance.NewService(ctx, balance.Options{
		DB: db, Notifier: alerts, Logger: logger,
		OnKeyEvaluated:   balanceKeyEvaluated(proxyRef),
		Interval:         time.Duration(cfg.Balance.EvalIntervalSec) * time.Second,
		PollTimeout:      time.Duration(cfg.Balance.PollTimeoutSec) * time.Second,
		WindowDays:       cfg.Balance.BurnWindowDays,
		MinSampleDays:    cfg.Balance.BurnMinDays,
		TierHours:        cfg.Balance.TierHours,
		RearmMilli:       cfg.Balance.RearmRatioMilli,
		FailureThreshold: cfg.Balance.FailureThreshold,
		SpikeRatioMilli:  *cfg.Balance.BurnSpikeRatioMilli,
		DropRatioMilli:   *cfg.Balance.DropRatioMilli,
		Settlement:       settlement,
		Sources:          balanceSources(base, proxyRef, logger),
	})
	svc.Start()
	logger.Info("余额观测已启用", "providers", len(base))
	return svc, nil
}

// balanceBindings 按渠道声明构造余额绑定基线。
func balanceBindings(
	cfg *config.Config,
	outboundClients *outboundClientRegistry,
) (map[string]balance.ChannelBinding, error) {
	out := make(map[string]balance.ChannelBinding, len(cfg.Providers))
	for _, p := range cfg.Providers {
		binding, ok, err := balanceBinding(p, outboundClients)
		if err != nil {
			return nil, err
		}
		if ok {
			out[p.Name] = binding
		}
	}
	return out, nil
}

// balanceBinding 构造单渠道余额绑定；未声明余额源时 ok=false。
func balanceBinding(p config.Provider, outboundClients *outboundClientRegistry) (balance.ChannelBinding, bool, error) {
	pb := p.Balance
	if pb == nil || pb.Source == "" || pb.Source == balance.SourceNone {
		return balance.ChannelBinding{}, false, nil
	}
	binding := balance.ChannelBinding{Kind: pb.Source}
	if pb.Below != "" {
		v, err := metering.ParsePrice(pb.Below)
		if err != nil {
			return balance.ChannelBinding{}, false, fmt.Errorf("渠道 %s balance.below 解析失败: %w", p.Name, err)
		}
		binding.BelowCredits = &v
	}
	var bcl *http.Client
	if p.ProxyURL != "" && pb.Source != balance.SourceManual {
		cl, err := outboundClients.bindBalance(p.ProxyURL)
		if err != nil {
			return balance.ChannelBinding{}, false, fmt.Errorf("渠道 %s 出站代理解析失败: %w", p.Name, err)
		}
		bcl = cl
	}
	if err := fillBalanceQuerier(&binding, p, pb, bcl); err != nil {
		return balance.ChannelBinding{}, false, err
	}
	return binding, true, nil
}

// fillBalanceQuerier 按余额源类型补齐查询器或币种。
func fillBalanceQuerier(
	binding *balance.ChannelBinding, p config.Provider, pb *config.ProviderBalance, client *http.Client,
) error {
	switch {
	case balance.IsBearer(pb.Source):
		// billing-compat 的币种不可自描述(new-api 随站点显示配置而变),经配置显式声明;
		// 其余 Bearer 源忽略该字段(config 校验已拒绝)。
		q, err := balance.ForWithClient(pb.Source, balance.SourceConfig{
			BaseURL:  p.BaseURL,
			Currency: strings.ToUpper(pb.Currency),
		}, client)
		if err != nil {
			return fmt.Errorf("渠道 %s 余额源构造失败: %w", p.Name, err)
		}
		binding.Querier = q
	case pb.Source == balance.SourceManual:
		binding.Currency = strings.ToUpper(pb.Currency)
	default:
		ak, sk := os.Getenv(pb.AccessKeyEnv), os.Getenv(pb.SecretKeyEnv)
		if ak == "" || sk == "" {
			return fmt.Errorf("渠道 %s 的余额凭证环境变量未设置(%s/%s)", p.Name, pb.AccessKeyEnv, pb.SecretKeyEnv)
		}
		q, err := balance.ForWithClient(pb.Source, balance.SourceConfig{AccessKey: ak, SecretKey: sk}, client)
		if err != nil {
			return fmt.Errorf("渠道 %s 余额源构造失败: %w", p.Name, err)
		}
		binding.Querier = q
	}
	return nil
}

// balanceKeyEvaluated 逐 key 余额回写(credit 桶联动):欠费 → 池冷却让位(幂等),
// 充值 → 提前释放;metrics 双记,与 upstream 侧 cause 分列。
func balanceKeyEvaluated(proxyRef func() *proxy.Proxy) func(string, string, bool, time.Time) {
	return func(provider, keyID string, exhausted bool, now time.Time) {
		if exhausted {
			proxy.CreditEvents.Inc("balance", "enter")
		} else {
			proxy.CreditEvents.Inc("balance", "release")
		}
		px := proxyRef()
		if px == nil {
			return
		}
		_, pools := px.Topology()
		if pool := pools[provider]; pool != nil {
			pool.RecordCreditExhausted(keyID, exhausted, now)
		}
	}
}

// balanceSources 运行期按拓扑快照映射余额绑定。
func balanceSources(
	base map[string]balance.ChannelBinding, proxyRef func() *proxy.Proxy, logger *slog.Logger,
) func() map[string]balance.ChannelBinding {
	return func() map[string]balance.ChannelBinding {
		px := proxyRef()
		if px == nil {
			return nil // 首轮评估早于 proxy 装配完成:空集跳过,下一轮拓扑已就绪(与 healthSources 同形)
		}
		providers, pools := px.Topology()
		out := make(map[string]balance.ChannelBinding, len(base))
		for _, p := range providers {
			binding, ok := balanceSnapshot(base, p, pools[p.Name].Snapshot(), logger)
			if ok {
				out[p.Name] = binding
			}
		}
		return out
	}
}

// balanceSnapshot 生成单渠道余额快照；热替换新增渠道的余额源需重启生效。
func balanceSnapshot(
	base map[string]balance.ChannelBinding, p config.Provider, keys []keypool.KeyView, logger *slog.Logger,
) (balance.ChannelBinding, bool) {
	binding, ok := base[p.Name]
	if !ok {
		if pb := p.Balance; pb != nil && pb.Source != "" && pb.Source != balance.SourceNone {
			logger.Warn("渠道余额源声明需重启生效", "provider", p.Name)
		}
		return balance.ChannelBinding{}, false
	}
	if !balance.IsBearer(binding.Kind) {
		binding.Keys = []balance.ChannelKey{{ID: store.AccountKeyID}}
		return binding, true
	}
	for _, kv := range keys {
		binding.Keys = append(binding.Keys, balance.ChannelKey{ID: kv.ID, Value: kv.Value, Disabled: kv.Disabled})
	}
	return binding, true
}
