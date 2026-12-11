// Package config 负责 muniu.yaml 的定位、环境变量展开和配置校验。
package config

import (
	"encoding/base64"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/goccy/go-yaml"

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

// logLevel / logFormat / currency 枚举。
var (
	logLevels     = map[string]bool{"debug": true, "info": true, "warn": true, "error": true}
	logForms      = map[string]bool{"json": true, "text": true}
	legalCurrency = map[string]bool{"CNY": true, "USD": true}
)

// Timeouts 三层超时，相互独立，不以总超时兜底。
// YAML 以秒为单位；Duration 方法供运行态消费。
type Timeouts struct {
	Dial       int64 `yaml:"dial"`
	FirstToken int64 `yaml:"first_token"`
	ChunkIdle  int64 `yaml:"chunk_idle"`
	// 首 token 前阶段预算(ADR-0026):nil=缺省(120s/4 次),0=不限。
	FailoverDeadlineSec *int `yaml:"failover_deadline_sec"`
	MaxAttempts         *int `yaml:"max_attempts"`
}

// DialDuration 建连超时。
func (t Timeouts) DialDuration() time.Duration { return time.Duration(t.Dial) * time.Second }

// FirstTokenDuration 首 token 超时。
func (t Timeouts) FirstTokenDuration() time.Duration {
	return time.Duration(t.FirstToken) * time.Second
}

// ChunkIdleDuration 帧间空闲超时。
func (t Timeouts) ChunkIdleDuration() time.Duration { return time.Duration(t.ChunkIdle) * time.Second }

// FailoverDeadlineDuration 首 token 前阶段总预算;nil 取 120s,0=不限。
func (t Timeouts) FailoverDeadlineDuration() time.Duration {
	if t.FailoverDeadlineSec == nil {
		return 120 * time.Second
	}
	if *t.FailoverDeadlineSec <= 0 {
		return 0
	}
	return time.Duration(*t.FailoverDeadlineSec) * time.Second
}

// MaxAttemptsValue 首 token 前最大真实上游尝试数;nil 取 4,0=不限。
func (t Timeouts) MaxAttemptsValue() int {
	if t.MaxAttempts == nil {
		return 4
	}
	if *t.MaxAttempts <= 0 {
		return 0
	}
	return *t.MaxAttempts
}

// ProviderBalance 渠道级余额源声明;nil = 不观测(零行为)。
// kind 值域单一事实点在 internal/balance(BalanceSourceTypes),非法值启动期拒绝。
type ProviderBalance struct {
	// Source 余额源:empty/none 缺省,manual 手动快照,其余为上游查询源。
	Source string `yaml:"source"`
	// Below 绝对告警阈值,余额币种十进制串(如 "10.00");可选。
	Below string `yaml:"below"`
	// Currency 币种声明(CNY|USD):manual 必填(录入校验基准);billing-compat 可选
	// (*_usd 字段族币种不可自描述,缺省 USD);其余源上游自述币种,声明即校验期拒绝。
	Currency string `yaml:"currency"`
	// AccessKeyEnv/SecretKeyEnv 云账务源(aliyun-bss/volc-bss)的凭证环境变量引用名
	// (与 keys[].env 同语义:存变量名不存明文);运行期 os.Getenv 解析,只存活于内存。
	AccessKeyEnv string `yaml:"access_key_env"`
	SecretKeyEnv string `yaml:"secret_key_env"`
}

// BalanceCfg 渠道余额观测全局参数;渠道级来源声明在 providers[].balance。
type BalanceCfg struct {
	Enabled          *bool   `yaml:"enabled"`           // 缺省 true;nil 区分未配置与显式关闭
	EvalIntervalSec  int     `yaml:"eval_interval_sec"` // 评估间隔,缺省 3600
	PollTimeoutSec   int     `yaml:"poll_timeout_sec"`  // 单次上游查询超时,缺省 10
	BurnWindowDays   int     `yaml:"burn_window_days"`  // 燃速回看窗口,缺省 7
	BurnMinDays      int     `yaml:"burn_min_days"`     // 最小消耗样本天数,不足则「数据不足」,缺省 2
	RearmRatioMilli  int64   `yaml:"rearm_ratio_milli"` // 告警迟滞回差,毫单位:1200=1.2 倍,须 [1000,10000],缺省 1200
	TierHours        []int64 `yaml:"tier_hours"`        // 剩余时间告警档位(小时),降序正值;缺省 30/14/7/3/1 天
	FailureThreshold int     `yaml:"failure_threshold"` // 余额源连续失败多少次发一次运维告警,缺省 3
	// BurnSpikeRatioMilli 燃速突变告警倍数,毫单位:5000=当前窗口日均 ≥ 上一窗口日均 5 倍触发;
	// nil=缺省 5000,0=禁用,负值校验期拒绝(指针区分「未配置」与「显式禁用」)。
	BurnSpikeRatioMilli *int64 `yaml:"burn_spike_ratio_milli"`
	// DropRatioMilli 余额骤降告警比例,毫单位:500=相邻成功快照间跌幅 ≥ 50% 触发(逐 key,Bearer 源);
	// nil=缺省 500,0=禁用,负值校验期拒绝。
	DropRatioMilli *int64 `yaml:"drop_ratio_milli"`
}

// Provider 上游供应商静态拓扑。
type Provider struct {
	Name    string `yaml:"name"`
	Adapter string `yaml:"adapter"`
	BaseURL string `yaml:"base_url"`
	// ProxyURL 渠道出站代理(http/https);validate 归一后为生效值(渠道声明 > outbound_proxy,
	// 两者皆空 = 传输层回落环境变量现状语义),下游 proxy/health/balance 只读本字段。
	ProxyURL                      string   `yaml:"proxy_url"`
	Auth                          string   `yaml:"auth"` // 鉴权声明；空按适配器缺省，bearer 发 Authorization Bearer，仅 anthropic 适配器消费
	NativeMultimodalEmbeddingsURL string   `yaml:"native_multimodal_embeddings_url"`
	Keys                          []KeyRef `yaml:"keys"`
	Weight                        int      `yaml:"weight"`
	Priority                      int      `yaml:"priority"`
	// NativeResponses responses 原生端点声明，声明制直通门控：缺省 false 时
	// responses 入站对该 provider 走既有 chat 翻译兜底。OpenAI 兼容不代表 responses 端点可用。
	NativeResponses bool `yaml:"native_responses"`
	// Balance 余额观测声明;nil = 不观测,数据面零行为变化。
	Balance *ProviderBalance `yaml:"balance"`
	// Quota 额度观测源声明;nil = 不观测(零请求/零落库/零捕获),数据面零行为变化。
	Quota *ProviderQuota `yaml:"quota"`
	// KeyStrategy 号池调度策略声明;空 = weighted(现状 smooth WRR,逐字节不变)。
	KeyStrategy string `yaml:"key_strategy"`
	// Health 渠道健康探针声明;nil = 渠道级全部跟随全局(free_probe 跟随 free_probe_enabled)。
	Health *ProviderHealth `yaml:"health"`
}

// ProviderQuota 渠道额度观测源声明:claude-oauth 被动头捕获(仅 oauth 渠道)、
// glm-plan/minimax-plan/mimo-plan/opencode-go 逐 key 主动查询、volc-ark 账户级签名查询。
type ProviderQuota struct {
	// Kind 源种类;值域与配对约束以 QuotaKindDecl 渲染为准(QuotaStrategyViolations 单源判定)。
	Kind string `yaml:"kind"`
	// AccessKeyEnv/SecretKeyEnv 云账务源(volc-ark)的凭证环境变量引用名
	// (与 balance 源同语义:存变量名不存明文);运行期 os.Getenv 解析,只存活于内存。
	AccessKeyEnv string `yaml:"access_key_env"`
	SecretKeyEnv string `yaml:"secret_key_env"`
}

// ProviderHealth 渠道级健康探针声明。
type ProviderHealth struct {
	// FreeProbe 渠道级免费控制面探针退订开关;nil = 跟随全局 health.free_probe_enabled。
	FreeProbe *bool `yaml:"free_probe"`
	// ProbeModel 付费推理探针模型(声明制);空 = 零推理探针,零付费请求。
	ProbeModel string `yaml:"probe_model"`
}

// HealthCfg 上游健康观测全局参数;渠道级探针声明在 providers[].health。
type HealthCfg struct {
	Enabled          *bool `yaml:"enabled"`            // 总开关(被动统计+熔断+探针),缺省 true;false 时路由行为与无此能力逐字节一致
	FreeProbeEnabled *bool `yaml:"free_probe_enabled"` // 免费控制面探针总闸,缺省 true;持 key 且适配器支持探针的渠道缺省全开
	ProbeIntervalSec int   `yaml:"probe_interval_sec"` // 探针间隔,缺省 300
	ProbeTimeoutSec  int   `yaml:"probe_timeout_sec"`  // 探针单次超时,缺省 10
	FailureThreshold int   `yaml:"failure_threshold"`  // 连续失败阈值,缺省 2
	OpenSeconds      int   `yaml:"open_seconds"`       // 熔断时长(degraded 计时),缺省 300
	SwitchWindowSec  int   `yaml:"switch_window_sec"`  // 别名换道率窗口,缺省 300
	SwitchRateMilli  int64 `yaml:"switch_rate_milli"`  // 换道率越线阈值,缺省 300(毫单位)
	SwitchMinSamples int   `yaml:"switch_min_samples"` // 换道率最低样本数,缺省 20(小分母不判定)
	// 半开并发试探上限(0=不限)与被动统计独立参数(ADR-0019 2026-11-27 修订)。
	HalfOpenMaxInflight *int  `yaml:"half_open_max_inflight"`
	PassiveWindowSec    int   `yaml:"passive_window_sec"`
	PassiveMinSamples   int   `yaml:"passive_min_samples"`
	PassiveRateMilli    int64 `yaml:"passive_rate_milli"`
}

// KeyRef key 引用成员:env(环境变量名,绝不存明文)或 account(oauth 账号引用,凭据在
// 账号存储),互斥;weight 参与 key 池 WRR。渠道内同构由 auth 声明约束(oauth 渠道全
// account,其余全 env)。
type KeyRef struct {
	Env     string `yaml:"env"`
	Account string `yaml:"account"`
	Weight  int    `yaml:"weight"`
}

// OAuthCfg OAuth 端点声明;部分声明即配置错误(半套声明让授权/刷新在运行期才炸)。
type OAuthCfg struct {
	AuthorizeURL string `yaml:"authorize_url"`
	TokenURL     string `yaml:"token_url"`
	ClientID     string `yaml:"client_id"`
	CallbackURL  string `yaml:"callback_url"`
}

// Complete OAuth 声明完整性:全部字段非空才可用(装配层判定刷新器/授权流启停)。
func (c OAuthCfg) Complete() bool {
	return c.AuthorizeURL != "" && c.TokenURL != "" && c.ClientID != "" && c.CallbackURL != ""
}

// Declared 是否有任何字段被声明(部分声明的校验依据)。
func (c OAuthCfg) Declared() bool {
	return c.AuthorizeURL != "" || c.TokenURL != "" || c.ClientID != "" || c.CallbackURL != ""
}

// AdminOIDCCfg 木牛 console 的Keycloak OIDC RP 声明;空段 = 联邦轨关闭(只剩共享令牌轨,
// 本地账密已删除)。ClientSecret 可空(公开客户端 + PKCE),非空时支持 ${VAR} 注入。
type AdminOIDCCfg struct {
	Issuer                string `yaml:"issuer"`
	ClientID              string `yaml:"client_id"`
	ClientSecret          string `yaml:"client_secret"`
	RedirectURL           string `yaml:"redirect_url"`
	PostLogoutRedirectURL string `yaml:"post_logout_redirect_url"` // Keycloak 登出后回跳地址(须在 client 登记)
}

// Complete 联邦可用前提:issuer/client_id/redirect_url 齐备(端点由发现文档解析)。
func (c AdminOIDCCfg) Complete() bool {
	return c.Issuer != "" && c.ClientID != "" && c.RedirectURL != ""
}

// Declared 是否有任何字段被声明(部分声明的校验依据)。
func (c AdminOIDCCfg) Declared() bool {
	return c.Issuer != "" || c.ClientID != "" || c.ClientSecret != "" || c.RedirectURL != "" ||
		c.PostLogoutRedirectURL != ""
}

// AdminCookiesSecure 管理面 cookie 是否带 Secure:显式配置优先,缺省按Keycloak issuer 协议推导。
func (c *Config) AdminCookiesSecure() bool {
	if c.AdminCookieSecure != nil {
		return *c.AdminCookieSecure
	}
	return strings.HasPrefix(strings.ToLower(c.AdminOIDC.Issuer), "https://")
}

// Candidate 是模型路由候选；优先级较小者先尝试，同优先级按权重随机确定起始候选。
type Candidate struct {
	Provider string `yaml:"provider"`
	Model    string `yaml:"model"`
	Priority int    `yaml:"priority"`
	Weight   int    `yaml:"weight"`
}

// MaxTopologyInt 拓扑数值域上界：failover 加权随机的 total 累加是数据面 int 运算，
// 超域巨值会溢出为负使加权随机失效。YAML 校验与 ReplaceTopology 两个入口共用同一域。
const MaxTopologyInt = int64(1<<31 - 1)

// PriceWindow 分时段倍率窗：整张价目卡按倍率缩放，多窗按声明顺序先匹配优先，
// 支持跨午夜，如 16:30-00:30。
type PriceWindow struct {
	Window     string `yaml:"window"`     // "HH:MM-HH:MM"；终点 24:00 为当日末；start>end 表示跨午夜
	Multiplier string `yaml:"multiplier"` // 人类可读倍率，"0.5" 表半价；≤4 位小数，取值 (0,10]
}

// Price 人类可读价目，按百万 Token 计；数值换算在装配期经 metering.ParsePrice 完成。
// CachedInput 与 VisionInput 缺省时均同 Input。
// TimeWindows 缺省时恒用缺省价；配置后按时区判定窗口，先声明先匹配，无命中回落缺省价。
type Price struct {
	Currency    string        `yaml:"currency"`
	Input       string        `yaml:"input"`
	CachedInput string        `yaml:"cached_input"`
	VisionInput string        `yaml:"vision_input"`
	Output      string        `yaml:"output"`
	Timezone    string        `yaml:"timezone"` // "UTC" 或 ±HH:MM 固定偏移；缺省 UTC，不引 tzdata，DST 时区请换算为 UTC 表达
	TimeWindows []PriceWindow `yaml:"time_windows"`
}

// SemanticCfg 保存语义缓存配置；启用缓存时必须设置 embedding_model。
type SemanticCfg struct {
	Enabled        bool    `yaml:"enabled"`
	EmbeddingModel string  `yaml:"embedding_model"` // 模型别名，走 model_routes
	Dim            int     `yaml:"dim"`             // 缺省 1536
	Threshold      float32 `yaml:"threshold"`       // 缺省 0.97
	TTLHours       int     `yaml:"ttl_hours"`       // 缺省 24
	Capacity       int     `yaml:"capacity"`        // 缺省 10000
}

// AuthCfg 平台 key 配置，全部可选；Secrets 空即平台 key 未启用。
// 吊销名单不再单独拉取，统一由控制快照下发（managed 下缺失即 fail-closed）。
type AuthCfg struct {
	PlatformKeySecrets []string `yaml:"platform_key_secrets"` // base64 编码的 HMAC 密钥，解码后 ≥16 字节，支持多把轮换。
}

// ControlPlaneCfg 共享控制面消费配置：standalone 完全关闭；managed 统一走快照/注册/命令/上报。
type ControlPlaneCfg struct {
	Mode                   string `yaml:"mode"`                      // standalone（缺省）| managed
	BaseURL                string `yaml:"base_url"`                  // 锦官控制 API 根地址，managed 必填
	Environment            string `yaml:"environment"`               // 注册环境标识，缺省 local
	InstanceID             string `yaml:"instance_id"`               // 实例标识，缺省 hostname-pid；重启需稳定可显式配置
	ServiceToken           string `yaml:"service_token"`             // 本地 pre-shared 服务令牌，仅限 loopback
	TokenURL               string `yaml:"token_url"`                 // Keycloak client credentials 令牌端点
	ClientID               string `yaml:"client_id"`                 // 机器 client id
	ClientSecret           string `yaml:"client_secret"`             // 机器 client secret，支持 ${VAR}
	SnapshotPublicKeyFile  string `yaml:"snapshot_public_key_file"`  // 可选静态 pin；空=走 JWKS
	SnapshotJWKSURL        string `yaml:"snapshot_jwks_url"`         // 空=由 base_url + /.well-known/jwks.json 派生
	PollIntervalSec        int    `yaml:"poll_interval_sec"`         // 快照轮询间隔，缺省 60
	HeartbeatIntervalSec   int    `yaml:"heartbeat_interval_sec"`    // 注册心跳间隔，缺省 30
	CommandPollIntervalSec int    `yaml:"command_poll_interval_sec"` // 命令 claim 间隔，缺省 15
	RequestTimeoutSec      int    `yaml:"request_timeout_sec"`       // 控制面单请求超时，缺省 10
}

// Managed 是否以控制面托管模式运行。
func (c ControlPlaneCfg) Managed() bool { return c.Mode == "managed" }

// ServiceAPICfg 服务只读 API（供锦官只读投影）；未声明任何身份即关闭。
// 本地 pre-shared 仅接受回环来源；managed 生产走 Keycloak 服务 token。
type ServiceAPICfg struct {
	Token         string   `yaml:"token"`          // 本地 pre-shared Bearer，仅回环；≥16 字符
	Issuer        string   `yaml:"issuer"`         // Keycloak realm issuer；声明即启用服务 token 校验
	Audience      string   `yaml:"audience"`       // 目标受众，缺省 muniu
	Clients       []string `yaml:"clients"`        // azp 白名单，如 jinguan-read-muniu
	RequiredScope string   `yaml:"required_scope"` // 必含 scope，缺省 service:read
}

// Enabled 是否配置了任一身份校验。
func (c ServiceAPICfg) Enabled() bool {
	return c.Token != "" || c.Issuer != "" || c.Audience != "" ||
		len(c.Clients) > 0 || c.RequiredScope != ""
}

// Keycloak 是否声明 Keycloak 服务 token 校验。
func (c ServiceAPICfg) Keycloak() bool { return c.Issuer != "" }

// ModelCapability 模型能力声明：(provider, model) 二元组必填、零通配、零内置。
// 声明了约束才干预，未声明即零干预透传。
type ModelCapability struct {
	Provider        string   `yaml:"provider" json:"provider"` // json tag 供拓扑控制面下发序列化
	Model           string   `yaml:"model" json:"model"`
	DropParams      []string `yaml:"drop_params" json:"drop_params"`             // 不支持参数黑名单，OpenAI 形态参数名
	ThinkingLock    bool     `yaml:"thinking_lock" json:"thinking_lock"`         // 思考不可关，关闭思考的指令按策略处置
	MaxOutputTokens int64    `yaml:"max_output_tokens" json:"max_output_tokens"` // 输出上限，0 为不限制；越界时 clamp max_tokens
}

// ImagePrice 同步生成的静态兜底报价，与 token 价目互不接管。
type ImagePrice struct {
	Currency string            `yaml:"currency"`
	Default  string            `yaml:"default"`
	Tiers    map[string]string `yaml:"tiers"`
}

// Config muniu.yaml 的运行态形态，启动后只读。
type Config struct {
	Server struct {
		Addr     string   `yaml:"addr"`
		Timeouts Timeouts `yaml:"timeouts"`
	} `yaml:"server"`
	Storage struct {
		SQLite struct {
			Path string `yaml:"path"`
		} `yaml:"sqlite"`
	} `yaml:"storage"`
	Log struct {
		Level  string `yaml:"level"`
		Format string `yaml:"format"`
	} `yaml:"log"`
	Auth    AuthCfg `yaml:"auth"`
	Metrics struct {
		Enabled bool `yaml:"enabled"` // 缺省 false；启用后提供 GET /metrics，Prometheus 文本协议
	} `yaml:"metrics"`
	Metering struct {
		FlushIntervalMs int    `yaml:"flush_interval_ms"`
		FlushBatch      int    `yaml:"flush_batch"`
		Sink            string `yaml:"sink"`             // local 或 control，缺省 local；managed 缺省 control
		BufferCapacity  int    `yaml:"buffer_capacity"`  // control 投递失败的本地缓冲行数上限，缺省 1_000_000
		Settlement      string `yaml:"settlement"`       // 本位币 CNY 或 USD，缺省 CNY；credit 锚定本位币，1 credit = 1e-9 本位币
		FXUSDCNYMilli   int64  `yaml:"fx_usd_cny_milli"` // 汇率，1 USD = fx/1000 CNY，如 7.200 即 7200；仅异币种价目需要
	} `yaml:"metering"`
	Alerts struct {
		WebhookURL     string `yaml:"webhook_url"`      // 告警 webhook 端点；空为告警关闭，零开销
		DedupWindowSec int    `yaml:"dedup_window_sec"` // 同事件键静默窗口，缺省 300s
	} `yaml:"alerts"`
	Balance      BalanceCfg      `yaml:"balance"`
	Health       HealthCfg       `yaml:"health"`
	ControlPlane ControlPlaneCfg `yaml:"control_plane"`
	ServiceAPI   ServiceAPICfg   `yaml:"service_api"`
	RateLimit    struct {
		Backend   string `yaml:"backend"`    // inmem 缺省，实例自治；redis 为共享视图的集群形态
		RedisAddr string `yaml:"redis_addr"` // backend=redis 必填，形如 host:port
	} `yaml:"ratelimit"`
	// 租户在途并发准入(ADR-0028):0=不限;覆盖表按租户 ID 生效。
	TenantDefaultMaxInflight int            `yaml:"tenant_default_max_inflight"`
	TenantMaxInflight        map[string]int `yaml:"tenant_max_inflight"`
	// OAuth OAuth 端点声明(订阅账号授权流与刷新,oauth-subscription-lane 契约);
	// 空段 = 授权流关闭(手动录入凭据仍可用),声明 oauth 渠道则四字段必齐。
	OAuth OAuthCfg `yaml:"oauth"`
	// AdminOIDC Keycloak统一身份联邦(admin-operators 契约);部分声明加载期拒绝。
	AdminOIDC AdminOIDCCfg `yaml:"admin_oidc"`
	// AdminCookieSecure 管理面 cookie 的 Secure 标记;未声明时按 admin_oidc.issuer 是否 https 推导。
	// 反代终止 TLS 时 r.TLS 恒为 nil,因此必须由部署显式表达。
	AdminCookieSecure *bool `yaml:"admin_cookie_secure"`
	// OutboundProxy 顶层出站代理缺省(http/https);渠道 proxy_url 未声明时回退。
	// 校验归一后该字段本身不再被下游消费(生效值已物化进各渠道)。
	OutboundProxy    string                 `yaml:"outbound_proxy"`
	Providers        []Provider             `yaml:"providers"`
	ModelRoutes      map[string][]Candidate `yaml:"model_routes"`
	ImagePricing     map[string]ImagePrice  `yaml:"image_pricing"`
	Pricing          map[string]Price       `yaml:"pricing"`
	Semantic         SemanticCfg            `yaml:"semantic"`
	Models           []ModelCapability      `yaml:"models"`
	StrictGovernance bool                   `yaml:"strict_governance"` // true 时命中约束即 400，缺省宽松放行并留痕
	Plugins          []PluginCfg            `yaml:"plugins"`           // WASM 插件静态注册；运行态增改走管理面
}

// PluginCfg 单个 WASM 插件的静态声明。资源缺省值与硬顶见 plugin 包 ResourceDefaults；
// 启用态、版本替换的运行态操作走管理面，重启后回到本 YAML 声明。
type PluginCfg struct {
	Name           string            `yaml:"name"`
	Path           string            `yaml:"path"`             // wasm 二进制路径，支持 ${VAR} 展开
	Enabled        *bool             `yaml:"enabled"`          // 缺省 true；nil 区分未配置与显式停用
	FailOpen       bool              `yaml:"fail_open"`        // true 时调用失败放行原请求；安全类插件如 PII 脱敏务必保持 false
	TimeoutMs      int64             `yaml:"timeout_ms"`       // 单次调用超时，0 取缺省 50
	MemoryLimitMiB int               `yaml:"memory_limit_mib"` // 实例内存上限，0 取缺省 64
	PoolSize       int               `yaml:"pool_size"`        // 实例池大小，0 取缺省 8
	Config         map[string]string `yaml:"config"`           // 透传插件的键值配置(get_config)
}

// ProviderByName 按名称取 provider，路由解析用。
func (c *Config) ProviderByName(name string) (Provider, bool) {
	for _, p := range c.Providers {
		if p.Name == name {
			return p, true
		}
	}
	return Provider{}, false
}

// varPattern 只展开 ${VAR} 引用形式，裸 $VAR 不动以避免误伤。
var varPattern = regexp.MustCompile(`\$\{([A-Za-z_][A-Za-z0-9_]*)\}`)

// envNamePattern 凭证环境变量引用名形态(与 keys[].env 同纪律:存名不存值)。
var envNamePattern = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// rejectRetiredKeys 拒绝已退役的分散控制拉取/ingest 配置键，避免被 YAML 解码静默忽略后
// 实例看起来仍走旧管子。greenfield 迁移：统一用 control_plane.mode=managed + 快照消费。
func rejectRetiredKeys(raw []byte) error {
	var doc map[string]any
	_ = yaml.Unmarshal(raw, &doc) // 语法错误交给后续强类型解码统一报
	if doc == nil {
		return nil
	}
	retired := []struct {
		section, key, replacement string
	}{
		{"control_plane", "pricing_url", "control_plane.mode: managed + base_url（统一快照）"},
		{"control_plane", "topology_url", "control_plane.mode: managed + base_url（统一快照）"},
		{"auth", "revocations_url", "control_plane.mode: managed（吊销随快照下发）"},
		{"auth", "revocations_interval_sec", "control_plane.mode: managed（吊销随快照下发）"},
		{"metering", "ingest_url", "metering.sink: control + control_plane.base_url"},
		{"metering", "ingest_token", "control_plane 服务身份（service_token 或 client credentials）"},
	}
	for _, r := range retired {
		if _, ok := sectionMap(doc, r.section)[r.key]; ok {
			return fmt.Errorf("配置键 %s.%s 已退役，改用 %s", r.section, r.key, r.replacement)
		}
	}
	if sink, ok := sectionMap(doc, "metering")["sink"].(string); ok && sink == "ingest" {
		return fmt.Errorf("metering.sink=ingest 已退役，改用 metering.sink: control（服务身份推送）")
	}
	return nil
}

// sectionMap 取顶层段为 map；缺失或类型异常返回空表。
func sectionMap(doc map[string]any, name string) map[string]any {
	section, _ := doc[name].(map[string]any)
	if section == nil {
		return map[string]any{}
	}
	return section
}

// Load 定位(-c > MUNIU_CONFIG > ./muniu.yaml)、展开、解析、校验，任何一步失败立即返回 error；
// 校验错误一次性列全。
func Load(pathFlag string) (*Config, error) {
	path, err := Locate(pathFlag)
	if err != nil {
		return nil, err
	}
	raw, err := os.ReadFile(path) //nolint:gosec // 路径来自 -c 参数或环境变量,属运维显式指定的启动入参
	if err != nil {
		return nil, fmt.Errorf("读取配置 %s: %w", path, err)
	}
	expanded, err := expandEnv(raw)
	if err != nil {
		return nil, err
	}
	var cfg Config
	if err := rejectRetiredKeys(expanded); err != nil {
		return nil, fmt.Errorf("解析 YAML %s: %w", path, err)
	}
	if err := yaml.Unmarshal(expanded, &cfg); err != nil {
		return nil, fmt.Errorf("解析 YAML %s: %w", path, err)
	}
	if err := cfg.validate(); err != nil {
		return nil, err
	}
	return &cfg, nil
}

// Locate 配置文件定位：显式参数 > 环境变量 > 工作目录默认名。
// 导出是为了让 SIGHUP 热加载与启动走同一解析链，消除路径双写。
func Locate(pathFlag string) (string, error) {
	if pathFlag != "" {
		return pathFlag, nil
	}
	if p := os.Getenv("MUNIU_CONFIG"); p != "" {
		return p, nil
	}
	return "./muniu.yaml", nil
}

// expandEnv 展开 ${VAR}；缺失变量收集全部后一次报错，fail-fast。
func expandEnv(raw []byte) ([]byte, error) {
	var missing []string
	out := varPattern.ReplaceAllFunc(raw, func(m []byte) []byte {
		name := varPattern.FindSubmatch(m)[1]
		if v, ok := os.LookupEnv(string(name)); ok {
			return []byte(v)
		}
		missing = append(missing, string(name))
		return m
	})
	if len(missing) > 0 {
		return nil, fmt.Errorf("环境变量未定义(全部列出): %s", strings.Join(missing, ", "))
	}
	return out, nil
}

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
	t.Dial = nonZeroInt64(t.Dial, 5)
	t.FirstToken = nonZeroInt64(t.FirstToken, 60)
	t.ChunkIdle = nonZeroInt64(t.ChunkIdle, 30)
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

// nonZeroInt64 0 取缺省;非零(含负值,由各自负值闸拒绝)原样保留。
func nonZeroInt64(v, def int64) int64 {
	if v != 0 {
		return v
	}
	return def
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
	validateMeteringSink(c.ControlPlane.Managed(), m.Sink, m.BufferCapacity, m.FlushBatch, add)
	if m.Sink == "" { // 缺省随模式物化：managed 必报锦官，standalone 本地
		if c.ControlPlane.Managed() {
			m.Sink = "control"
		} else {
			m.Sink = "local"
		}
	}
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
		if bufferCapacity != 0 && bufferCapacity < flushBatch {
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
func (c *Config) validatePricing(add problemAdder) {
	// 本位币 settlement 为 credit 锚定点；异币种价目必须配置汇率，禁止静默混币种
	settlement := strings.ToUpper(c.Metering.Settlement)
	if settlement == "" {
		settlement = "CNY"
	}
	if !metering.ValidSettlement(settlement) {
		add("metering.settlement 非法 %q(允许 CNY|USD)", c.Metering.Settlement)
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
func validateQuoteCurrency(alias, currency, settlement string, fxMilli int64, add problemAdder) {
	if !legalCurrency[strings.ToUpper(currency)] {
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
		} else if !legalCurrency[strings.ToUpper(b.Currency)] {
			add("providers[%d](%s) balance.currency 非法 %q(billing-compat 可选声明,允许 CNY|USD,缺省 USD)",
				i, p.Name, b.Currency)
		}
	}
	rejectCloudCreds(i, p, add)
}

// validateManualBalance manual 源:币种必填,云账务凭证字段拒收。
func validateManualBalance(i int, p Provider, add problemAdder) {
	b := p.Balance
	if !legalCurrency[strings.ToUpper(b.Currency)] {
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
