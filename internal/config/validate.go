// Package config 负责 muniu.yaml 的定位、环境变量展开和配置校验。
package config

import (
	"encoding/base64"
	"errors"
	"fmt"
	"net"
	"net/url"
	"regexp"
	"strings"

	"github.com/solvela/muniu/internal/adapter"
	"github.com/solvela/muniu/internal/balance"
	"github.com/solvela/muniu/internal/health"
	"github.com/solvela/muniu/internal/metering"
)

// 适配器取值和错误提示共用 adapter.Types()，避免与实际可装配类型不一致。
var (
	adapterNames  = supportedAdapters(adapter.Types())
	adapterDomain = strings.Join(adapter.Types(), "|")
)

func supportedAdapters(types []string) map[string]bool {
	m := make(map[string]bool, len(types))
	for _, t := range types {
		m[t] = true
	}
	return m
}

// logLevel / logFormat 枚举;币种取值域单源 metering.ValidCurrency(原静态枚举已删,消除双源)。
var (
	logLevels = map[string]bool{"debug": true, "info": true, "warn": true, "error": true}
	logForms  = map[string]bool{"json": true, "text": true}
)

// envNamePattern 凭证环境变量引用名形态(与 keys[].env 同纪律:存名不存值)。
var envNamePattern = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// problemAdder 问题收集器:各校验段共用同一实例,追加顺序即报错顺序。
type problemAdder func(format string, args ...any)

// validate 结构校验；所有问题攒进同一错误一次性报全。
func (c *Config) validate() error {
	var problems []string
	add := func(format string, args ...any) {
		problems = append(problems, fmt.Sprintf(format, args...))
	}

	// 分段只做书写拆分:调用顺序即问题聚合顺序(契约),各段共享同一收集器追加。
	c.validateCore(add)
	c.validateBalance(add)
	c.validateHealth(add)
	c.validatePlugins(add)
	c.validateProviders(add)
	c.validateModelRoutes(add)
	c.validatePricing(add)
	c.validateSemantic(add)
	c.validateOutboundProxy(add)
	c.validateAdminOIDC(add)

	if len(problems) > 0 {
		return errors.New("配置校验失败(全部列出):\n  - " + strings.Join(problems, "\n  - "))
	}
	return nil
}

// validateCore 服务/日志/存储/计量/鉴权/告警段:缺省物化与值域校验。
func (c *Config) validateCore(add problemAdder) {
	c.validateServer(add)
	c.validateLog(add)
	if c.Storage.SQLite.Path == "" {
		c.Storage.SQLite.Path = "data/muniu.db"
	}
	c.validateControlPlane(add) // 先定型 managed/standalone，计量 sink 缺省依赖模式
	c.validateMetering(add)
	c.validateAuth(add)
	c.validateAlerts(add)
	c.validateServiceAPI(add)
	if c.TenantDefaultMaxInflight < 0 {
		add("tenant_default_max_inflight(%d) 不可为负(0=不限)", c.TenantDefaultMaxInflight)
	}
	for id, v := range c.TenantMaxInflight {
		if v < 0 {
			add("tenant_max_inflight[%s](%d) 不可为负(0=不限)", id, v)
		}
	}
}

// validateServer 监听地址缺省与三层超时:0 为未配置取缺省,负数为配错拒绝启动。
// 负值字段不物化(保持原值留给拒绝路径观测),非负字段各自按 0 取缺省。
func (c *Config) validateServer(add problemAdder) {
	if c.Server.Addr == "" {
		c.Server.Addr = ":8787"
	}
	t := &c.Server.Timeouts
	if t.Dial <= 0 || t.FirstToken <= 0 || t.ChunkIdle <= 0 {
		if t.Dial < 0 || t.FirstToken < 0 || t.ChunkIdle < 0 {
			add("server.timeouts 不可为负: %+v", c.Server.Timeouts)
		}
	}
	t.Dial = zeroTo(t.Dial, int64(5))
	t.FirstToken = zeroTo(t.FirstToken, int64(60))
	t.ChunkIdle = zeroTo(t.ChunkIdle, int64(30))
	validateFailoverBudget(t, add)
}

// validateFailoverBudget 首 token 前预算字段:0=不限,负值拒绝。
func validateFailoverBudget(t *Timeouts, add problemAdder) {
	if t.FailoverDeadlineSec != nil && *t.FailoverDeadlineSec < 0 {
		add("server.timeouts.failover_deadline_sec(%d) 不可为负(0=不限)", *t.FailoverDeadlineSec)
	}
	if t.MaxAttempts != nil && *t.MaxAttempts < 0 {
		add("server.timeouts.max_attempts(%d) 不可为负(0=不限)", *t.MaxAttempts)
	}
}

// validateLog 日志级别与格式:空取缺省,非空须在枚举内。
func (c *Config) validateLog(add problemAdder) {
	if c.Log.Level == "" {
		c.Log.Level = "info"
	} else if !logLevels[c.Log.Level] {
		add("log.level 非法 %q(允许 debug|info|warn|error)", c.Log.Level)
	}
	if c.Log.Format == "" {
		c.Log.Format = "json"
	} else if !logForms[c.Log.Format] {
		add("log.format 非法 %q(允许 json|text)", c.Log.Format)
	}
}

// validateMetering 计量落盘参数与 sink 取值。
func (c *Config) validateMetering(add problemAdder) {
	m := &c.Metering
	if m.FlushIntervalMs == 0 {
		m.FlushIntervalMs = 500
	}
	if m.FlushBatch == 0 {
		m.FlushBatch = 256
	}
	if m.FlushIntervalMs < 0 || m.FlushBatch < 0 {
		add("metering 配置非法(flush_interval_ms/flush_batch 不可为负)")
	}
	if m.BufferCapacity < 0 {
		add("metering.buffer_capacity 不可为负")
	}
	if m.BufferCapacity == 0 { // 缺省物化，消费方(main.go)不再各自兜底
		m.BufferCapacity = 1_000_000
	}
	if m.Sink == "" { // 缺省随模式物化：managed 必报锦官，standalone 本地；先物化再校验，容量约束对默认 sink 同样生效
		if c.ControlPlane.Managed() {
			m.Sink = "control"
		} else {
			m.Sink = "local"
		}
	}
	// settlement 缺省与大写归一在此物化，消费方(main.go)不再各自兜底；
	// 取值校验仍在 validatePricing 与异币种汇率检查同段（调用顺序即问题聚合顺序）。
	materializeSettlement(&m.Settlement)
	validateMeteringSink(c.ControlPlane.Managed(), m.Sink, m.BufferCapacity, m.FlushBatch, add)
}

// materializeSettlement 本位币缺省与大写归一物化；空值取缺省，非空统一大写。
func materializeSettlement(settlement *string) {
	if *settlement == "" {
		*settlement = metering.DefaultSettlement
		return
	}
	*settlement = strings.ToUpper(*settlement)
}

// validateMeteringSink sink 取值与 control 形态下的容量约束。
func validateMeteringSink(managed bool, sink string, bufferCapacity, flushBatch int, add problemAdder) {
	switch sink {
	case "":
		return // 后续按模式物化
	case "local":
		if managed {
			add("control_plane.mode=managed 时 metering.sink 必须为 control(LLM 用量只由本服务上报)")
		}
	case "control":
		if !managed {
			add("metering.sink=control 需要 control_plane.mode=managed")
		}
		// 缓冲容量须 ≥ 攒批量，否则单批永远装不进缓冲，续传死锁
		if bufferCapacity < flushBatch {
			add("metering.buffer_capacity(%d) 不可小于 flush_batch(%d)", bufferCapacity, flushBatch)
		}
	default:
		add("metering.sink 非法 %q(允许 local|control)", sink)
	}
}

// validateAuth 平台 key 密钥。
func (c *Config) validateAuth(add problemAdder) {
	for i, sec := range c.Auth.PlatformKeySecrets {
		raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(sec))
		if err != nil || len(raw) < 16 {
			add("auth.platform_key_secrets[%d] 非法(须 base64,解码后 ≥16 字节)", i)
		}
	}
}

// validateAlerts 告警 webhook 与去重窗口。
func (c *Config) validateAlerts(add problemAdder) {
	if c.Alerts.WebhookURL != "" {
		if !isAbsoluteHTTPURL(c.Alerts.WebhookURL) {
			add("alerts.webhook_url 非法: %q(须为 http(s) 端点)", c.Alerts.WebhookURL)
		}
	}
	if c.Alerts.DedupWindowSec < 0 {
		add("alerts.dedup_window_sec 不可为负")
	}
}

// validateBalance 余额观测全局参数:缺省物化与值域校验。
func (c *Config) validateBalance(add problemAdder) {
	b := &c.Balance
	if b.Enabled == nil {
		v := true
		b.Enabled = &v
	}
	if b.EvalIntervalSec < 0 || b.PollTimeoutSec < 0 ||
		b.BurnWindowDays < 0 || b.BurnMinDays < 0 || b.FailureThreshold < 0 {
		add("balance 数值配置不可为负(eval_interval_sec/poll_timeout_sec/burn_window_days/burn_min_days/failure_threshold)")
	}
	b.EvalIntervalSec = zeroTo(b.EvalIntervalSec, 3600)
	b.PollTimeoutSec = zeroTo(b.PollTimeoutSec, 10)
	b.BurnWindowDays = zeroTo(b.BurnWindowDays, 7)
	b.BurnMinDays = zeroTo(b.BurnMinDays, 2)
	b.FailureThreshold = zeroTo(b.FailureThreshold, 3)
	validateMilliKnob(b.BurnSpikeRatioMilli, &b.BurnSpikeRatioMilli, 5000, add,
		"balance.burn_spike_ratio_milli(%d) 不可为负(非负毫单位,0=禁用)")
	validateMilliKnob(b.DropRatioMilli, &b.DropRatioMilli, 500, add,
		"balance.drop_ratio_milli(%d) 不可为负(非负毫单位,0=禁用)")
	b.RearmRatioMilli = zeroTo(b.RearmRatioMilli, 1200)
	if b.RearmRatioMilli < 1000 || b.RearmRatioMilli > 10000 {
		add("balance.rearm_ratio_milli(%d) 须在 [1000,10000]:低于 1000 无迟滞回差,告警会在触发线附近抖动",
			b.RearmRatioMilli)
	}
	validateTierHours(&b.TierHours, add)
}

// validateTierHours 档位表:缺省物化 + 逐项正数与严格降序(索引 0 为剩余最多的最浅档)。
func validateTierHours(tiers *[]int64, add problemAdder) {
	if len(*tiers) == 0 {
		*tiers = []int64{720, 336, 168, 72, 24} // 30 天/14 天/7 天/3 天/1 天
	}
	for j, h := range *tiers {
		if h <= 0 {
			add("balance.tier_hours[%d] 须为正小时数,实际 %d", j, h)
			continue
		}
		if j > 0 && h >= (*tiers)[j-1] {
			add("balance.tier_hours 须严格降序(索引 0 为剩余最多的最浅档),%d 处失序", j)
		}
	}
}

// zeroTo 0 = 未配置取缺省;其余值(含负值,由各段负值闸先行拒绝)原样保留。
func zeroTo[T int | int64 | float32](v, def T) T {
	if v == 0 {
		return def
	}
	return v
}

// validateMilliKnob 异常消耗告警旋钮:nil=缺省,0=禁用是合法形态,负值拒绝
// (指针区分未配置与显式禁用)。
func validateMilliKnob(raw *int64, dst **int64, def int64, add problemAdder, negMsg string) {
	if raw == nil {
		v := def
		*dst = &v
		return
	}
	if *raw < 0 {
		add(negMsg, *raw)
	}
}

// validateHealth 健康观测全局参数与渠道级探针声明校验。
func (c *Config) validateHealth(add problemAdder) {
	h := &c.Health
	if h.Enabled == nil {
		v := true
		h.Enabled = &v
	}
	if h.FreeProbeEnabled == nil {
		v := true
		h.FreeProbeEnabled = &v
	}
	h.ProbeIntervalSec = zeroTo(h.ProbeIntervalSec, 300)
	h.ProbeTimeoutSec = zeroTo(h.ProbeTimeoutSec, 10)
	h.FailureThreshold = zeroTo(h.FailureThreshold, 2)
	h.OpenSeconds = zeroTo(h.OpenSeconds, 300)
	h.SwitchWindowSec = zeroTo(h.SwitchWindowSec, 300)
	h.SwitchMinSamples = zeroTo(h.SwitchMinSamples, 20)
	h.PassiveWindowSec = zeroTo(h.PassiveWindowSec, 300)
	h.PassiveMinSamples = zeroTo(h.PassiveMinSamples, 20)
	h.PassiveRateMilli = zeroTo(h.PassiveRateMilli, 300)
	validateHealthNumeric(h, add)
	h.SwitchRateMilli = zeroTo(h.SwitchRateMilli, 300)
	if h.SwitchRateMilli < 0 {
		add("health.switch_rate_milli(%d) 不可为负(非负毫单位)", h.SwitchRateMilli)
	}
	validateHealthExtended(h, add)
	// 渠道级:声明 probe_model 的渠道必须持 key(无 key 渠道探针无从发起),
	// 且适配器必须具备推理探针端点形态(gemini 仅支持免费控制面探针,声明即拒绝,不静默无效)
	for i, p := range c.Providers {
		if p.Health == nil || p.Health.ProbeModel == "" {
			continue
		}
		if len(p.Keys) == 0 {
			add("providers[%d](%s) 声明 health.probe_model 但 keys 为空(无 key 渠道探针无从发起)", i, p.Name)
		}
		if !health.InferenceProbeSupported(p.Adapter) {
			add("providers[%d](%s) 适配器 %s 不支持推理探针,请移除 health.probe_model(免费控制面探针不受影响)", i, p.Name, p.Adapter)
		}
	}
}

// validateHealthExtended 被动/半开扩展参数值域。
func validateHealthExtended(h *HealthCfg, add problemAdder) {
	if h.PassiveRateMilli < 0 {
		add("health.passive_rate_milli(%d) 不可为负(非负毫单位)", h.PassiveRateMilli)
	}
	if h.HalfOpenMaxInflight != nil && *h.HalfOpenMaxInflight < 0 {
		add("health.half_open_max_inflight(%d) 不可为负(0=不限)", *h.HalfOpenMaxInflight)
	}
}

// validateHealthNumeric 健康观测正整数参数逐项负值闸(报错含字段名)。
func validateHealthNumeric(h *HealthCfg, add problemAdder) {
	for name, v := range map[string]int{
		"probe_interval_sec": h.ProbeIntervalSec, "probe_timeout_sec": h.ProbeTimeoutSec,
		"failure_threshold": h.FailureThreshold, "open_seconds": h.OpenSeconds,
		"switch_window_sec": h.SwitchWindowSec, "switch_min_samples": h.SwitchMinSamples,
		"passive_window_sec": h.PassiveWindowSec, "passive_min_samples": h.PassiveMinSamples,
	} {
		if v < 0 {
			add("health.%s(%d) 不可为负(正整数秒/次)", name, v)
		}
	}
}

// validateControlPlane 控制面模式与身份/验签配置：managed 缺身份或验签即拒绝启动（卖不过失败关闭）。
func (c *Config) validateControlPlane(add problemAdder) {
	cp := &c.ControlPlane
	if cp.Mode == "" {
		cp.Mode = "standalone"
	}
	if cp.Mode != "standalone" && cp.Mode != "managed" {
		add("control_plane.mode 非法 %q(允许 standalone|managed)", cp.Mode)
		return
	}
	if !cp.Managed() {
		rejectStandaloneControlFields(*cp, add)
		return
	}
	if strings.TrimSpace(cp.Environment) == "" {
		cp.Environment = "local"
	}
	validateControlIntervals(cp, add)
	validateManagedEndpoint(*cp, add)
	validateManagedIdentity(*cp, add)
}

// validateControlIntervals 物化缺省并校验控制面循环参数。
func validateControlIntervals(cp *ControlPlaneCfg, add problemAdder) {
	cp.PollIntervalSec = zeroTo(cp.PollIntervalSec, 60)
	cp.HeartbeatIntervalSec = zeroTo(cp.HeartbeatIntervalSec, 30)
	cp.CommandPollIntervalSec = zeroTo(cp.CommandPollIntervalSec, 15)
	cp.RequestTimeoutSec = zeroTo(cp.RequestTimeoutSec, 10)
	if cp.PollIntervalSec < 0 || cp.HeartbeatIntervalSec < 0 ||
		cp.CommandPollIntervalSec < 0 || cp.RequestTimeoutSec <= 0 {
		add("control_plane 轮询/心跳/命令/超时参数非法(间隔非负、request_timeout_sec 为正)")
	}
}

// rejectStandaloneControlFields standalone 下任何控制面字段都是误导性残留，拒绝启动。
func rejectStandaloneControlFields(cp ControlPlaneCfg, add problemAdder) {
	if cp.BaseURL != "" || cp.Environment != "" || cp.ServiceToken != "" || cp.TokenURL != "" ||
		cp.ClientID != "" || cp.ClientSecret != "" || cp.SnapshotPublicKeyFile != "" ||
		cp.SnapshotJWKSURL != "" {
		add("control_plane.mode=standalone 时不得声明 base_url/environment/服务身份/验签来源(要接入控制面请显式设 managed)")
	}
}

// validateManagedEndpoint managed 控制面地址必须为绝对 http(s) URL。
func validateManagedEndpoint(cp ControlPlaneCfg, add problemAdder) {
	if cp.BaseURL == "" {
		add("control_plane.mode=managed 时 base_url 必填")
		return
	}
	if !isAbsoluteHTTPURL(cp.BaseURL) {
		add("control_plane.base_url 非法: %q(须为 http(s) 绝对 URL)", cp.BaseURL)
	}
	if cp.SnapshotJWKSURL != "" && !isAbsoluteHTTPURL(cp.SnapshotJWKSURL) {
		add("control_plane.snapshot_jwks_url 非法: %q(须为 http(s) 绝对 URL)", cp.SnapshotJWKSURL)
	}
}

// validateManagedIdentity 身份形态：client credentials 或 loopback pre-shared 二选一，不可混用。
func validateManagedIdentity(cp ControlPlaneCfg, add problemAdder) {
	hasStatic := strings.TrimSpace(cp.ServiceToken) != ""
	hasClient := cp.TokenURL != "" || cp.ClientID != "" || cp.ClientSecret != ""
	if hasStatic && hasClient {
		add("control_plane 服务身份形态互斥：service_token 与 token_url/client_id/client_secret 只能声明一组")
		return
	}
	if !hasStatic && !hasClient {
		add("control_plane.mode=managed 需要服务身份(service_token 或 client credentials)")
		return
	}
	if hasClient {
		validateClientCredentials(cp, add)
		return
	}
	validateStaticIdentity(cp, add)
}

// validateClientCredentials 机器身份三件套齐全且 token_url 为绝对 http(s)。
func validateClientCredentials(cp ControlPlaneCfg, add problemAdder) {
	if cp.TokenURL == "" || cp.ClientID == "" || cp.ClientSecret == "" {
		add("control_plane client credentials 须 token_url/client_id/client_secret 成套声明")
		return
	}
	if !isAbsoluteHTTPURL(cp.TokenURL) {
		add("control_plane.token_url 非法: %q(须为 http(s) 绝对 URL)", cp.TokenURL)
	}
}

// validateStaticIdentity pre-shared 仅限 loopback 且 token 足够长。
func validateStaticIdentity(cp ControlPlaneCfg, add problemAdder) {
	if len(cp.ServiceToken) < 16 {
		add("control_plane.service_token 过短(≥16 字符)")
	}
	if cp.BaseURL != "" && !isLoopbackURL(cp.BaseURL) {
		add("control_plane.service_token(pre-shared) 仅限 loopback；非本机控制面请用 client credentials")
	}
}

// validateServiceAPI 服务只读 API 身份：本地令牌须足够长；Keycloak 段须成套声明。
func (c *Config) validateServiceAPI(add problemAdder) {
	s := &c.ServiceAPI
	if s.Token != "" && len(s.Token) < 16 {
		add("service_api.token 过短(≥16 字符)")
	}
	if s.Issuer == "" {
		if s.Audience != "" || len(s.Clients) > 0 || s.RequiredScope != "" {
			add("service_api 的 audience/clients/required_scope 须与 issuer 成套声明")
		}
		return
	}
	c.validateServiceAPIKeycloak(add)
}

// validateServiceAPIKeycloak Keycloak 段值域与缺省物化。
func (c *Config) validateServiceAPIKeycloak(add problemAdder) {
	s := &c.ServiceAPI
	if !isAbsoluteHTTPURL(s.Issuer) {
		add("service_api.issuer 非法: %q(须为 http(s) 绝对 URL)", s.Issuer)
	}
	if len(s.Clients) == 0 {
		add("service_api.issuer 声明时必须配置 clients 白名单")
	}
	for _, client := range s.Clients {
		if strings.TrimSpace(client) == "" {
			add("service_api.clients 不可包含空值")
			break
		}
	}
	if s.Audience == "" {
		s.Audience = "muniu"
	}
	if s.RequiredScope == "" {
		s.RequiredScope = "service:read"
	}
}

// isLoopbackURL URL 主机是否为 loopback/localhost。
func isLoopbackURL(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil {
		return false
	}
	host := strings.ToLower(u.Hostname())
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// isAbsoluteHTTPURL http(s) 绝对 URL(有 host);解析失败同判非法。
func isAbsoluteHTTPURL(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil {
		return false
	}
	return (u.Scheme == "http" || u.Scheme == "https") && u.Host != ""
}

// validatePlugins 插件声明:缺省启用、重名、路径与资源上限。
func (c *Config) validatePlugins(add problemAdder) {
	pluginNames := map[string]bool{}
	for i, pl := range c.Plugins {
		if pl.Enabled == nil { // 缺省启用；nil 区分未配置与显式停用
			v := true
			c.Plugins[i].Enabled = &v
		}
		if pl.Name == "" {
			add("plugins[%d] 缺 name", i)
			continue
		}
		if pluginNames[pl.Name] {
			add("plugins[%d] name %q 重名", i, pl.Name)
		}
		pluginNames[pl.Name] = true
		validatePluginEntry(i, pl, add)
	}
}

// validatePluginEntry 单插件值域:路径必填、超时硬顶与资源上限。
func validatePluginEntry(i int, pl PluginCfg, add problemAdder) {
	if pl.Path == "" {
		add("plugins[%d](%s) 缺 path", i, pl.Name)
	}
	if pl.TimeoutMs < 0 {
		add("plugins[%d](%s) timeout_ms 不可为负", i, pl.Name)
	}
	if pl.TimeoutMs > 10_000 {
		add("plugins[%d](%s) timeout_ms(%d) 超过硬顶 10000(请求体钩子超 10s 属配错)", i, pl.Name, pl.TimeoutMs)
	}
	if pl.MemoryLimitMiB < 0 || pl.MemoryLimitMiB > 256 {
		add("plugins[%d](%s) memory_limit_mib 须在 1..256,实际 %d", i, pl.Name, pl.MemoryLimitMiB)
	}
	if pl.PoolSize < 0 || pl.PoolSize > 64 {
		add("plugins[%d](%s) pool_size 须在 1..64,实际 %d", i, pl.Name, pl.PoolSize)
	}
}

// validateAdminOIDC 联邦段值域:成套声明、issuer/redirect_url 为绝对 http(s) URL。
func (c *Config) validateAdminOIDC(add problemAdder) {
	o := c.AdminOIDC
	if !o.Declared() {
		return
	}
	if !o.Complete() {
		add("admin_oidc 段部分声明非法: issuer/client_id/redirect_url 必须成套声明")
		return
	}
	if !isAbsoluteHTTPURL(o.Issuer) {
		add("admin_oidc.issuer 非法: %q(须为 http(s) 绝对 URL)", o.Issuer)
	}
	if !isAbsoluteHTTPURL(o.RedirectURL) {
		add("admin_oidc.redirect_url 非法: %q(须为 http(s) 绝对 URL)", o.RedirectURL)
	}
	if o.PostLogoutRedirectURL != "" && !isAbsoluteHTTPURL(o.PostLogoutRedirectURL) {
		add("admin_oidc.post_logout_redirect_url 非法: %q(须为 http(s) 绝对 URL)", o.PostLogoutRedirectURL)
	}

}

// validateProviders 渠道声明:名称/适配器/URL/鉴权/限额与余额源(先做 auth 共享校验)。
func (c *Config) validateProviders(add problemAdder) {
	if len(c.Providers) == 0 {
		add("providers 至少需要一个")
	}
	// auth/账号声明共享校验(与 proxy.ReplaceTopology 同源,值域契约不得只在 YAML 源生效)
	for _, v := range AuthDeclarationViolations(c.Providers, c.OAuth) {
		add("%s", v)
	}
	// quota/key_strategy 声明共享校验(同源两判,值域契约不得只在 YAML 源生效)
	for _, v := range QuotaStrategyViolations(c.Providers) {
		add("%s", v)
	}
	seen := map[string]bool{}
	for i, p := range c.Providers {
		if p.Name == "" {
			add("providers[%d] 缺 name", i)
			continue
		}
		if seen[p.Name] {
			add("providers[%d] name %q 重名", i, p.Name)
		}
		seen[p.Name] = true
		validateProviderShape(i, p, add)
	}
}

// validateProviderShape 单渠道值域:适配器/URL/声明一致性/限额/余额源/权重优先级。
func validateProviderShape(i int, p Provider, add problemAdder) {
	if !adapterNames[p.Adapter] {
		add("providers[%d](%s) adapter 非法 %q(允许 %s)", i, p.Name, p.Adapter, adapterDomain)
	}
	if !isAbsoluteHTTPURL(p.BaseURL) {
		add("providers[%d](%s) base_url 非法: %q", i, p.Name, p.BaseURL)
	}
	if p.ProxyURL != "" {
		if err := validateOutboundProxyURL(p.ProxyURL); err != nil {
			add("providers[%d](%s) proxy_url 非法: %v", i, p.Name, err)
		}
	}
	validateNativeMultimodalURL(i, p, add)
	if p.NativeResponses && (p.Adapter == "anthropic" || p.Adapter == "gemini") {
		// 声明制直通：native_responses 是 openai 系 responses 端点的声明。
		// 桥接族声明即配置错误：anthropic 走 messages 直通，适配器类型即声明；
		// gemini 为桥接翻译型，无原生直通 lane；静默 no-op 会让误声明看起来已生效
		add("providers[%d](%s) native_responses 仅 openai 系适配器可声明(anthropic/gemini 为桥接型)", i, p.Name)
	}
	validateProviderBalance(i, p, add)
	validateProviderLimits(i, p, add)
}

// validateNativeMultimodalURL 多模态嵌入端点声明:仅 qwen 支持,且须 http(s) 绝对 URL 无 fragment。
func validateNativeMultimodalURL(i int, p Provider, add problemAdder) {
	raw := p.NativeMultimodalEmbeddingsURL
	if raw == "" {
		return
	}
	u, err := url.Parse(raw)
	if p.Adapter != "qwen" {
		add("providers[%d](%s) native_multimodal_embeddings_url 仅 qwen 适配器支持", i, p.Name)
	}
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.Fragment != "" {
		add("providers[%d](%s) native_multimodal_embeddings_url 非法: %q(须为 http(s) 绝对 URL)",
			i, p.Name, raw)
	}
}

// validateProviderLimits key 列表、权重与优先级值域。
func validateProviderLimits(i int, p Provider, add problemAdder) {
	if len(p.Keys) == 0 {
		add("providers[%d](%s) keys 不能为空", i, p.Name)
	}
	for j, k := range p.Keys {
		if int64(k.Weight) > MaxTopologyInt {
			add("providers[%d](%s).keys[%d] weight 超出数值域(≤%d)", i, p.Name, j, MaxTopologyInt)
		}
	}
	if p.Weight <= 0 || int64(p.Weight) > MaxTopologyInt {
		add("providers[%d](%s) weight 必须 >0 且 ≤%d, 实际 %d", i, p.Name, MaxTopologyInt, p.Weight)
	}
	if p.Priority < 0 || int64(p.Priority) > MaxTopologyInt {
		add("providers[%d](%s) priority 必须在 [0,%d], 实际 %d", i, p.Name, MaxTopologyInt, p.Priority)
	}
}

// validateModelRoutes 路由别名候选:引用完整性、缺省字段与值域。
func (c *Config) validateModelRoutes(add problemAdder) {
	for alias, cands := range c.ModelRoutes {
		if len(cands) == 0 {
			add("model_routes[%s] 候选列表为空", alias)
			continue
		}
		for j, cd := range cands {
			if _, ok := c.ProviderByName(cd.Provider); !ok {
				add("model_routes[%s].candidates[%d] 引用不存在的 provider %q", alias, j, cd.Provider)
			}
			if cd.Model == "" {
				add("model_routes[%s].candidates[%d] 缺 model", alias, j)
			}
			if cd.Priority < 0 || int64(cd.Priority) > MaxTopologyInt {
				add("model_routes[%s].candidates[%d] priority 必须在 [0,%d], 实际 %d", alias, j, MaxTopologyInt, cd.Priority)
			}
			if int64(cd.Weight) > MaxTopologyInt {
				add("model_routes[%s].candidates[%d] weight 超出数值域(≤%d)", alias, j, MaxTopologyInt)
			}
		}
	}
}

// validatePricing 本位币与价目/图片价目:异币种必须配汇率,时间窗倍率走 metering 解析器。
// settlement 缺省与大写归一已在 validateMetering 物化,此处只做取值校验。
func (c *Config) validatePricing(add problemAdder) {
	// 本位币 settlement 为 credit 锚定点；异币种价目必须配置汇率，禁止静默混币种
	settlement := c.Metering.Settlement
	if !metering.ValidSettlement(settlement) {
		add("metering.settlement 非法 %q(允许 CNY|USD)", settlement)
	}
	c.validateImagePricing(settlement, add)
	c.validateModelPricing(settlement, add)
	c.validateModelCapabilities(add)
}

// validateImagePricing 图片价目:先解析再换汇,两者各自报错。
func (c *Config) validateImagePricing(settlement string, add problemAdder) {
	for alias, pr := range c.ImagePricing {
		price, err := metering.ParseImagePrice(pr.Currency, pr.Default, pr.Tiers)
		if err != nil {
			add("image_pricing[%s]: %v", alias, err)
			continue
		}
		if _, err := metering.SettleImagePrice(price, settlement, c.Metering.FXUSDCNYMilli); err != nil {
			add("image_pricing[%s]: %v", alias, err)
		}
	}
}

// validateModelPricing 模型价目:币种合法性、异币种汇率与分时段倍率窗。
func (c *Config) validateModelPricing(settlement string, add problemAdder) {
	for alias, pr := range c.Pricing {
		validateQuoteCurrency(alias, pr.Currency, settlement, c.Metering.FXUSDCNYMilli, add)
		// 分时段倍率窗：直接引用 metering 解析器做 fail-fast，错误并入整体一次报全
		if pr.Timezone != "" {
			if _, err := metering.ParseZoneOffset(pr.Timezone); err != nil {
				add("pricing[%s] %v", alias, err)
			}
		}
		for j, tw := range pr.TimeWindows {
			if _, _, err := metering.ParseWindowMinutes(tw.Window); err != nil {
				add("pricing[%s].time_windows[%d] %v", alias, j, err)
			}
			if _, err := metering.ParseMultiplier(tw.Multiplier); err != nil {
				add("pricing[%s].time_windows[%d].multiplier %q 非法(须 (0,10] 内、≤4 位小数)",
					alias, j, tw.Multiplier)
			}
		}
	}
}

// validateQuoteCurrency 报价币种合法性;异币种必须配置汇率(省略币种按本位币)。
// 币种白名单单源 metering.ValidCurrency(原 config 本地枚举已删)。
func validateQuoteCurrency(alias, currency, settlement string, fxMilli int64, add problemAdder) {
	if !metering.ValidCurrency(strings.ToUpper(currency)) {
		add("pricing[%s] currency 非法 %q(允许 CNY|USD)", alias, currency)
	}
	quoteCur := strings.ToUpper(currency)
	if quoteCur == "" {
		quoteCur = settlement
	}
	if quoteCur != settlement && fxMilli <= 0 {
		add("pricing[%s] 报价币种 %s ≠ 本位币 %s,须配置 metering.fx_usd_cny_milli(USD→CNY 毫单位)",
			alias, quoteCur, settlement)
	}
}

// validateModelCapabilities 模型能力目录:声明制零内置;引用完整性、二元组唯一性、值域在此 fail-fast
func (c *Config) validateModelCapabilities(add problemAdder) {
	seenCaps := map[string]bool{}
	for i, mc := range c.Models {
		where := fmt.Sprintf("models[%d](%s,%s)", i, mc.Provider, mc.Model)
		if mc.Provider == "" {
			add("models[%d] 缺 provider", i)
			continue
		}
		if _, ok := c.ProviderByName(mc.Provider); !ok {
			add("%s 引用不存在的 provider %q", where, mc.Provider)
		}
		if mc.Model == "" {
			add("models[%d] 缺 model", i)
		}
		key := mc.Provider + "\x00" + mc.Model
		if seenCaps[key] {
			add("%s 重名声明((provider, model) 二元组必须唯一)", where)
		}
		seenCaps[key] = true
		if mc.MaxOutputTokens < 0 {
			add("%s max_output_tokens 不可为负: %d", where, mc.MaxOutputTokens)
		}
		validateDropParams(where, mc.DropParams, add)
	}
}

// validateDropParams 请求参数治理声明:空白值会静默失效,协议结构字段禁止治理。
func validateDropParams(where string, dps []string, add problemAdder) {
	for j, dp := range dps {
		// 空白值若放行，与运行时精确匹配永不命中，声明静默失效且零告警，必须 fail-fast
		if strings.TrimSpace(dp) == "" {
			add("%s drop_params[%d] 不可为空", where, j)
			continue
		}
		if dp != strings.TrimSpace(dp) {
			add("%s drop_params[%d] %q 含首尾空白(将导致声明静默失效)", where, j, dp)
		}
		// 协议结构字段是请求骨架而非采样参数，删除必然破坏出站请求，治理语义不覆盖
		switch dp {
		case "model", "messages", "stream":
			add("%s drop_params[%d] %q 为协议结构字段,禁止声明治理", where, j, dp)
		}
	}
}

// validateSemantic 语义缓存:缺省物化、嵌入别名引用完整性与值域。
func (c *Config) validateSemantic(add problemAdder) {
	sc := &c.Semantic
	if sc.Enabled {
		materializeSemanticDefaults(sc)
	}
	validateEmbeddingModel(c, add)
	if sc.Dim < 0 || sc.Threshold < 0 || sc.Threshold > 1 || sc.TTLHours < 0 || sc.Capacity < 0 {
		add("semantic 数值配置非法(dim/threshold/ttl_hours/capacity 不可为负,threshold ∈ (0,1])")
	}
}

// materializeSemanticDefaults 启用态的缺省参数物化(0 = 未配置)。
func materializeSemanticDefaults(sc *SemanticCfg) {
	sc.Dim = zeroTo(sc.Dim, 1536)
	sc.Threshold = zeroTo(sc.Threshold, 0.97)
	sc.TTLHours = zeroTo(sc.TTLHours, 24)
	sc.Capacity = zeroTo(sc.Capacity, 10_000)
}

// validateEmbeddingModel 嵌入模型必填与引用完整性。
func validateEmbeddingModel(c *Config, add problemAdder) {
	sc := &c.Semantic
	if !sc.Enabled {
		return
	}
	model := strings.TrimSpace(sc.EmbeddingModel)
	if model == "" {
		add("semantic.embedding_model 必填(enabled=true 时)")
		return
	}
	// 引用完整性：嵌入模型别名必须已在 model_routes 定义，否则语义缓存运行期每次嵌入
	// 都被 model_not_found 拒绝，表现为缓存静默全空且启动无任何告警
	if _, ok := c.ModelRoutes[sc.EmbeddingModel]; !ok {
		add("semantic.embedding_model %q 未在 model_routes 中定义", sc.EmbeddingModel)
	}
}

// validateOutboundProxy 出站代理形态闸与渠道归一(须在校验末尾:仅合法声明参与归一)。
func (c *Config) validateOutboundProxy(add problemAdder) {
	if c.OutboundProxy != "" {
		if err := validateOutboundProxyURL(c.OutboundProxy); err != nil {
			add("outbound_proxy 非法: %v", err)
		}
	}
	// 出站代理归一:渠道声明 > 顶层缺省物化进渠道字段(两者皆空保持空串 = 传输层回落
	// ProxyFromEnvironment 现状语义)。放在校验末尾:仅合法声明参与归一,非法值由上方拒绝。
	for i := range c.Providers {
		if c.Providers[i].ProxyURL == "" {
			c.Providers[i].ProxyURL = c.OutboundProxy
		}
	}
}

// validateOutboundProxyURL 出站代理形态闸:scheme 仅 http/https(socks5 需 x/net 传递依赖,
// 不在依赖白名单,加载期拒绝并提示支持形态);URL 解析失败或缺 host 同拒。
// 错误信息一律脱敏(URL 允许内嵌 userinfo 凭证,拒绝文案不得回显原文)。
func validateOutboundProxyURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil {
		// url.Error 的 Error() 会内嵌原始输入(可能含 userinfo 凭证),只取底层原因
		detail := "形态非法"
		if inner := errors.Unwrap(err); inner != nil {
			detail = inner.Error()
		}
		return fmt.Errorf("无法解析(须为 http/https 绝对 URL): %s", detail)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return fmt.Errorf("scheme %q 不支持(仅 http/https)", u.Scheme)
	}
	if u.Host == "" {
		return fmt.Errorf("%q 缺 host(须为 http/https 绝对 URL)", u.Redacted())
	}
	return nil
}

// validateProviderBalance 渠道级余额源声明校验:kind 合法性、按来源类的字段约束
// 与阈值金额解析在此 fail-fast,问题并入整体校验一次报全。
func validateProviderBalance(i int, p Provider, add problemAdder) {
	if p.Balance == nil {
		return
	}
	src := p.Balance.Source
	if src == "" {
		src = balance.SourceNone
	}
	if !legalBalanceSource(src) {
		add("providers[%d](%s) balance.source 非法 %q(允许 %s)",
			i, p.Name, p.Balance.Source, strings.Join(balance.Types(), "|"))
		return
	}
	if src == balance.SourceNone {
		rejectNoneSourceFields(i, p, add)
		return
	}
	validateBalanceBelow(i, p, add)
	switch {
	case balance.IsBearer(src):
		validateBearerBalance(i, p, src, add)
	case src == balance.SourceManual:
		validateManualBalance(i, p, add)
	default: // 云账务
		validateCloudBalance(i, p, add)
	}
}

// rejectNoneSourceFields source=none 时其余字段一律不得声明。
func rejectNoneSourceFields(i int, p Provider, add problemAdder) {
	b := p.Balance
	if b.Below == "" && b.Currency == "" && b.AccessKeyEnv == "" && b.SecretKeyEnv == "" {
		return
	}
	add("providers[%d](%s) balance.source 为 none 时其余字段不得声明", i, p.Name)
}

// validateBalanceBelow 阈值金额须为余额币种十进制串(≤9 位小数,不接受符号与空白)。
func validateBalanceBelow(i int, p Provider, add problemAdder) {
	if p.Balance.Below == "" {
		return
	}
	if _, err := metering.ParsePrice(p.Balance.Below); err != nil {
		add("providers[%d](%s) balance.below 非法 %q(须为余额币种十进制串,≤9 位小数,不接受符号与空白)",
			i, p.Name, p.Balance.Below)
	}
}

// legalBalanceSource 余额源须在 balance.Types() 值域内(单一事实点在 balance 包)。
func legalBalanceSource(src string) bool {
	for _, k := range balance.Types() {
		if k == src {
			return true
		}
	}
	return false
}

// validateBearerBalance Bearer 族:仅 billing-compat 可声明币种,云账务凭证字段拒收。
func validateBearerBalance(i int, p Provider, src string, add problemAdder) {
	b := p.Balance
	// 币种声明纪律:其余 Bearer 源上游自述币种,声明即谎报,拒绝;
	// billing-compat 的 *_usd 字段族不自带可信币种语义——new-api 随站点显示配置
	// (QuotaDisplayType)可产出 CNY 数值,协议面无法自动判定,故允许显式声明(缺省 USD)。
	if b.Currency != "" {
		if src != balance.SourceBillingCompat {
			add("providers[%d](%s) balance.currency 仅 manual/billing-compat 源声明(%s 币种由上游响应决定)",
				i, p.Name, src)
		} else if !metering.ValidCurrency(strings.ToUpper(b.Currency)) {
			add("providers[%d](%s) balance.currency 非法 %q(billing-compat 可选声明,允许 CNY|USD,缺省 USD)",
				i, p.Name, b.Currency)
		}
	}
	rejectCloudCreds(i, p, add)
}

// validateManualBalance manual 源:币种必填,云账务凭证字段拒收。
func validateManualBalance(i int, p Provider, add problemAdder) {
	b := p.Balance
	if !metering.ValidCurrency(strings.ToUpper(b.Currency)) {
		add("providers[%d](%s) balance.currency 非法 %q(manual 源必填,允许 CNY|USD)", i, p.Name, b.Currency)
	}
	rejectCloudCreds(i, p, add)
}

// rejectCloudCreds 非云账务源声明凭证字段即拒绝(凭证只归云账务)。
func rejectCloudCreds(i int, p Provider, add problemAdder) {
	if p.Balance.AccessKeyEnv == "" && p.Balance.SecretKeyEnv == "" {
		return
	}
	add("providers[%d](%s) balance 凭证字段仅云账务源(aliyun-bss/volc-bss)接受", i, p.Name)
}

// validateCloudBalance 云账务源:币种不得声明,凭证环境变量引用成对必填且须为变量名。
func validateCloudBalance(i int, p Provider, add problemAdder) {
	b := p.Balance
	if b.Currency != "" {
		add("providers[%d](%s) balance.currency 仅 manual/billing-compat 源声明(云账务币种由上游响应决定)",
			i, p.Name)
	}
	for _, pair := range [][2]string{
		{"access_key_env", b.AccessKeyEnv},
		{"secret_key_env", b.SecretKeyEnv},
	} {
		if pair[1] == "" {
			add("providers[%d](%s) balance.%s 必填(云账务源)", i, p.Name, pair[0])
			continue
		}
		if !envNamePattern.MatchString(pair[1]) {
			add("providers[%d](%s) balance.%s 非法 %q(须为环境变量名,存名不存值)",
				i, p.Name, pair[0], pair[1])
		}
	}
}
