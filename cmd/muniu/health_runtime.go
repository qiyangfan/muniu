package main

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/solvela/muniu/internal/alerting"
	"github.com/solvela/muniu/internal/config"
	"github.com/solvela/muniu/internal/health"
	"github.com/solvela/muniu/internal/keypool"
	"github.com/solvela/muniu/internal/proxy"
)

func startHealth(mgr *health.Manager) {
	if mgr != nil {
		mgr.Start()
	}
}

// halfOpenMaxInflight nil=缺省(-1 交由 Manager 兜底 1),0=不限。
func halfOpenMaxInflight(v *int) int {
	if v == nil {
		return -1
	}
	return *v
}

// newHealthManager 构造上游健康观测；显式关闭时返回 nil。
func newHealthManager(
	ctx context.Context, cfg *config.Config, alerts *alerting.Notifier, logger *slog.Logger,
	proxyRef func() *proxy.Proxy, outboundClients *outboundClientRegistry,
) *health.Manager {
	if cfg.Health.Enabled != nil && !*cfg.Health.Enabled {
		return nil
	}
	base := healthChannelBase(cfg)
	mgr := health.NewManager(ctx, health.Options{
		Interval:            time.Duration(cfg.Health.ProbeIntervalSec) * time.Second,
		Timeout:             time.Duration(cfg.Health.ProbeTimeoutSec) * time.Second,
		FailureThreshold:    cfg.Health.FailureThreshold,
		OpenFor:             time.Duration(cfg.Health.OpenSeconds) * time.Second,
		SwitchWindow:        time.Duration(cfg.Health.SwitchWindowSec) * time.Second,
		SwitchMinSamples:    cfg.Health.SwitchMinSamples,
		SwitchRateMilli:     cfg.Health.SwitchRateMilli,
		HalfOpenMaxInflight: halfOpenMaxInflight(cfg.Health.HalfOpenMaxInflight),
		PassiveWindow:       time.Duration(cfg.Health.PassiveWindowSec) * time.Second,
		PassiveMinSamples:   cfg.Health.PassiveMinSamples,
		PassiveRateMilli:    cfg.Health.PassiveRateMilli,
		Logger:              logger,
		Sources:             healthSources(base, proxyRef, logger, outboundClients),
		Emit:                healthEmitter(alerts),
	})
	logger.Info("上游健康观测已启用", "free_probe", cfg.Health.FreeProbeEnabled == nil || *cfg.Health.FreeProbeEnabled)
	return mgr
}

// healthChannelBase 按 YAML 声明构造渠道探测基线（全渠道入 Sources）。
//
// 无 key 渠道零探针载体，但被动统计与状态推进（open 计时到期转半开）依赖周期 tick
// 触达——排除在外会让被动降级永不进入试探期，即永久熔断。
func healthChannelBase(cfg *config.Config) map[string]health.Channel {
	base := make(map[string]health.Channel, len(cfg.Providers))
	for _, p := range cfg.Providers {
		ch := health.Channel{Name: p.Name, Adapter: p.Adapter, BaseURL: p.BaseURL, Auth: p.Auth}
		ch.FreeProbe = freeProbeEnabled(cfg, p) && health.ProbeSupported(p.Adapter) && len(p.Keys) > 0
		if p.Health != nil && p.Health.ProbeModel != "" && len(p.Keys) > 0 && health.InferenceProbeSupported(p.Adapter) {
			ch.ProbeModel = p.Health.ProbeModel
		}
		base[p.Name] = ch
	}
	return base
}

// freeProbeEnabled 渠道级退订优先于全局缺省。
func freeProbeEnabled(cfg *config.Config, p config.Provider) bool {
	free := cfg.Health.FreeProbeEnabled == nil || *cfg.Health.FreeProbeEnabled
	if p.Health != nil && p.Health.FreeProbe != nil {
		free = *p.Health.FreeProbe
	}
	return free
}

// healthSources 运行期按拓扑快照映射探针目标；首轮早于 proxy 装配完成时返回空集。
func healthSources(
	base map[string]health.Channel, proxyRef func() *proxy.Proxy, logger *slog.Logger,
	outboundClients *outboundClientRegistry,
) func() map[string]health.Channel {
	return func() map[string]health.Channel {
		px := proxyRef()
		if px == nil {
			return nil // 首轮探针早于 proxy 装配完成:空集跳过,下一轮拓扑已就绪
		}
		providers, pools := px.Topology()
		out := make(map[string]health.Channel, len(base))
		for _, p := range providers {
			ch, ok := healthChannelSnapshot(base, p, pools[p.Name].ProbeKeys(time.Now()), logger, outboundClients)
			if ok {
				out[p.Name] = ch
			}
		}
		return out
	}
}

// healthChannelSnapshot 生成单渠道探针快照；热替换新增渠道无基线时跳过。
func healthChannelSnapshot(
	base map[string]health.Channel, p config.Provider, keys []keypool.ProbeKey, logger *slog.Logger,
	outboundClients *outboundClientRegistry,
) (health.Channel, bool) {
	ch, ok := base[p.Name]
	if !ok {
		return health.Channel{}, false // 热替换新增渠道的探针声明需重启生效(与余额源同口径)
	}
	if p.ProxyURL != "" {
		// 渠道声明出站代理:探针与推理同路出站(代理不可达计入探针失败,与数据面同口径)
		if cl, err := outboundClients.client(p.ProxyURL); err == nil {
			ch.Outbound = cl
		} else if errors.Is(err, errOutboundProxyInactive) ||
			errors.Is(err, errOutboundClientRegistryClosed) {
			logger.Warn("渠道出站代理尚未同步到当前拓扑,跳过本轮探针",
				"provider", p.Name, "error", err.Error())
			return health.Channel{}, false
		} else {
			logger.Warn("渠道出站代理解析失败,探针走默认出站", "provider", p.Name, "error", err.Error())
		}
	}
	for _, kv := range keys {
		ch.Keys = append(ch.Keys, health.ChannelKey{ID: kv.ID, Value: kv.Value})
	}
	return ch, true
}

// healthEmitter 健康事件 → 告警。
func healthEmitter(alerts *alerting.Notifier) func(health.Event) {
	return func(e health.Event) {
		switch e.Kind {
		case "provider_degraded":
			alerts.EmitContext("provider_degraded:"+e.Provider, "warning", e.Summary,
				map[string]any{"provider": e.Provider, "reason": e.Reason})
		case "provider_recovered":
			alerts.EmitContext("provider_recovered:"+e.Provider, "info", e.Summary,
				map[string]any{"provider": e.Provider})
		case "switch_rate_exceeded":
			alerts.EmitContext("switch_rate_exceeded:"+e.Provider, "warning", e.Summary,
				map[string]any{"alias": e.Provider})
		}
	}
}
