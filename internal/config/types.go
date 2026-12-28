package config

import (
	"strings"
	"time"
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
		BufferCapacity  int    `yaml:"buffer_capacity"`  // control 投递失败的本地缓冲行数上限，0 取缺省 1_000_000（validate 物化）
		Settlement      string `yaml:"settlement"`       // 本位币 CNY|USD,空取 CNY 大写归一(validate 物化);1 credit = 1e-9 本位币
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
