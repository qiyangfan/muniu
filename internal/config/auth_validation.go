// auth/账号声明跨源共享校验(oauth-subscription-lane 契约):YAML 加载(config.validate)
// 与控制面拓扑守门(proxy.ReplaceTopology)消费同一套判定——值域契约只在 YAML 源生效
// 即跨 lane 行为劈叉(评审域一 P1)。违规描述带 provider 名,位置前缀由调用方语境自定。
package config

import (
	"fmt"
	"net/url"

	"github.com/solvela/muniu/internal/adapter"
)

// AuthDeclarationViolations auth 声明值域/适配器兼容/渠道内同构/重复引用/oauth 段
// 完整性的全量判定;返回违规描述列表,零违规返回 nil。
func AuthDeclarationViolations(provs []Provider, oauth OAuthCfg) []string {
	var out []string
	out = append(out, oauthViolations(oauth)...)
	// 渠道内重复账号引用:同渠道重复引用同一账号会建两个同 ID 池成员,凭据同步只达首个,
	// 其余成员持装配期旧 token 永久 401 摆动——加载期拒绝(对齐 providers 重名先例)。
	accountsByRef := map[string]string{}
	for _, p := range provs {
		out = append(out, providerAuthViolations(p, oauth)...)
		out = append(out, keyDeclarationViolations(p, accountsByRef)...)
	}
	return out
}

// oauthViolations oauth 段完整性:成套声明,且各 URL 须为 http(s) 绝对 URL 无 fragment。
func oauthViolations(oauth OAuthCfg) []string {
	var out []string
	if oauth.Declared() && !oauth.Complete() {
		out = append(out, "oauth 段部分声明非法: authorize_url/token_url/client_id/callback_url 必须成套声明")
	}
	for _, u := range []struct{ name, v string }{
		{"authorize_url", oauth.AuthorizeURL},
		{"token_url", oauth.TokenURL},
		{"callback_url", oauth.CallbackURL},
	} {
		if u.v == "" {
			continue
		}
		pu, perr := url.Parse(u.v)
		if perr != nil || (pu.Scheme != "http" && pu.Scheme != "https") || pu.Host == "" || pu.Fragment != "" {
			out = append(out, fmt.Sprintf("oauth.%s 非法: %q(须为 http(s) 绝对 URL)", u.name, u.v))
		}
	}
	return out
}

// providerAuthViolations 渠道级 auth 声明:仅 anthropic 支持声明,值域与 oauth 段依赖。
func providerAuthViolations(p Provider, oauth OAuthCfg) []string {
	if p.Auth == "" {
		return nil
	}
	var out []string
	// 仅 Anthropic 支持声明鉴权方式;值域文案经 adapter.AuthDecl 单源渲染。
	if p.Adapter != "anthropic" {
		out = append(out, fmt.Sprintf("provider(%s) auth 仅 anthropic 适配器支持(其余形态鉴权固有)", p.Name))
	} else if p.Auth != adapter.AuthDefault && p.Auth != adapter.AuthBearer && p.Auth != adapter.AuthOAuth {
		out = append(out, fmt.Sprintf("provider(%s) auth 非法 %q(允许 %s)", p.Name, p.Auth, adapter.AuthDecl()))
	}
	if p.Auth == adapter.AuthOAuth && !oauth.Complete() {
		out = append(out,
			fmt.Sprintf("provider(%s) auth=oauth 需要 oauth 段完整声明(authorize_url/token_url/client_id/callback_url)",
				p.Name))
	}
	return out
}

// keyDeclarationViolations 渠道内 key 声明:oauth 渠道须全为账号引用、同渠道账号不得重复引用。
func keyDeclarationViolations(p Provider, accountsByRef map[string]string) []string {
	var out []string
	for _, k := range p.Keys {
		out = append(out, keyRefFormViolations(p, k)...)
		if k.Account == "" {
			continue
		}
		if prev, dup := accountsByRef[k.Account]; dup && prev == p.Name {
			out = append(out, fmt.Sprintf(
				"provider(%s) keys 账号引用重复: %s(同渠道重复引用使凭据同步失准,每账号至多一个成员)",
				p.Name, k.Account))
		}
		accountsByRef[k.Account] = p.Name
	}
	return out
}

// keyRefFormViolations 单 key 引用形态:oauth 渠道须全为 account,其余渠道不得用 account。
func keyRefFormViolations(p Provider, k KeyRef) []string {
	var out []string
	// 渠道内同构:鉴权头形态是适配器级语义,混编成员会让适配器 per-key 分叉特例
	if p.Auth == adapter.AuthOAuth {
		if k.Env != "" || k.Account == "" {
			out = append(out, fmt.Sprintf("provider(%s) keys oauth 渠道 keys 须全部为账号引用(account)", p.Name))
		}
	} else if k.Account != "" {
		out = append(out, fmt.Sprintf("provider(%s) keys 账号引用仅限 auth: oauth 渠道", p.Name))
	}
	if k.Env == "" && k.Account == "" {
		out = append(out, fmt.Sprintf("provider(%s) keys 缺 env 或 account 引用", p.Name))
	}
	return out
}

// quota 源种类值域(单源判定,QuotaKindDecl 渲染;未声明 = none,零行为变化)。
const (
	QuotaKindNone        = "none"
	QuotaKindClaudeOAuth = "claude-oauth"
	QuotaKindGLMPlan     = "glm-plan"
	QuotaKindMiniMaxPlan = "minimax-plan"
	QuotaKindMiMoPlan    = "mimo-plan"
	QuotaKindOpenCodeGo  = "opencode-go"
	QuotaKindVolcArk     = "volc-ark"
)

// key_strategy 号池调度策略值域(weighted 缺省,未声明零变化;ADR-0029 策略声明制)。
const (
	KeyStrategyWeighted     = "weighted"
	KeyStrategySequential   = "sequential"
	KeyStrategyLeastUsed    = "least_used"
	KeyStrategyRemaining    = "remaining"
	KeyStrategySoonestReset = "soonest_reset"
)

var quotaKindSet = map[string]bool{
	QuotaKindNone: true, QuotaKindClaudeOAuth: true, QuotaKindGLMPlan: true,
	QuotaKindMiniMaxPlan: true, QuotaKindMiMoPlan: true, QuotaKindOpenCodeGo: true,
	QuotaKindVolcArk: true,
}

var keyStrategySet = map[string]bool{
	KeyStrategyWeighted: true, KeyStrategySequential: true, KeyStrategyLeastUsed: true,
	KeyStrategyRemaining: true, KeyStrategySoonestReset: true,
}

// QuotaKindDecl quota 源值域文案(拒绝文案与 example 注释同源渲染)。
func QuotaKindDecl() string {
	return QuotaKindNone + "|" + QuotaKindClaudeOAuth + "|" + QuotaKindGLMPlan + "|" +
		QuotaKindMiniMaxPlan + "|" + QuotaKindMiMoPlan + "|" + QuotaKindOpenCodeGo + "|" + QuotaKindVolcArk
}

// KeyStrategyDecl 调度策略值域文案(同源渲染)。
func KeyStrategyDecl() string {
	return KeyStrategyWeighted + "|" + KeyStrategySequential + "|" + KeyStrategyLeastUsed + "|" +
		KeyStrategyRemaining + "|" + KeyStrategySoonestReset
}

// QuotaStrategyViolations 渠道级 quota 源与调度策略声明校验:值域 + 配对(YAML 加载与
// 控制面拓扑守门两源同判,与 AuthDeclarationViolations 同域)。返回违规描述列表。
func QuotaStrategyViolations(provs []Provider) []string {
	var out []string
	for _, p := range provs {
		out = append(out, quotaKindViolations(p)...)
		if p.KeyStrategy != "" && !keyStrategySet[p.KeyStrategy] {
			out = append(out, fmt.Sprintf("provider(%s) key_strategy 非法 %q(允许 %s)",
				p.Name, p.KeyStrategy, KeyStrategyDecl()))
		}
	}
	return out
}

// quotaKindViolations 单渠道额度源值域与凭据配对校验。
func quotaKindViolations(p Provider) []string {
	q := p.Quota
	if q == nil {
		return nil
	}
	if q.Kind == "" {
		return []string{fmt.Sprintf("provider(%s) quota.kind 缺失(允许 %s;不观测请整段删除)",
			p.Name, QuotaKindDecl())}
	}
	if !quotaKindSet[q.Kind] {
		return []string{fmt.Sprintf("provider(%s) quota.kind 非法 %q(允许 %s)",
			p.Name, q.Kind, QuotaKindDecl())}
	}
	if msg := quotaPairingViolation(p); msg != "" {
		return []string{msg}
	}
	return nil
}

// quotaPairingViolation 单渠道额度源与 auth/凭据形态配对;空串表示合法。
func quotaPairingViolation(p Provider) string {
	q := p.Quota
	if q.Kind == QuotaKindClaudeOAuth && (p.Adapter != "anthropic" || p.Auth != adapter.AuthOAuth) {
		return fmt.Sprintf("provider(%s) quota.kind=claude-oauth 须声明在 auth: oauth 的 anthropic 渠道", p.Name)
	}
	if isBearerPlanKind(q.Kind) && p.Auth == adapter.AuthOAuth {
		return fmt.Sprintf("provider(%s) quota.kind=%s 为逐 key bearer 源,oauth 渠道不可声明", p.Name, q.Kind)
	}
	if q.Kind == QuotaKindVolcArk && (q.AccessKeyEnv == "" || q.SecretKeyEnv == "") {
		return fmt.Sprintf("provider(%s) quota.kind=volc-ark 为账户级 Access-Key 源,须声明 access_key_env/secret_key_env", p.Name)
	}
	return ""
}

// isBearerPlanKind 逐 key bearer 套餐源(GLM/MiniMax/MiMo/OpenCode):凭据即渠道成员自身 key。
func isBearerPlanKind(k string) bool {
	return k == QuotaKindGLMPlan || k == QuotaKindMiniMaxPlan ||
		k == QuotaKindMiMoPlan || k == QuotaKindOpenCodeGo
}
