// Package quotakind 保存额度源的统一值域与装配类别。
package quotakind

import "strings"

// KindNone 和同组常量是额度源稳定的配置值。
const (
	KindNone        = "none"
	KindClaudeOAuth = "claude-oauth"
	KindGLMPlan     = "glm-plan"
	KindMiniMaxPlan = "minimax-plan"
	KindMiMoPlan    = "mimo-plan"
	KindOpenCodeGo  = "opencode-go"
	KindVolcArk     = "volc-ark"
)

// Mode 表示额度源的运行类别。
type Mode uint8

const (
	// ModeNone 表示不采集额度。
	ModeNone Mode = iota
	// ModePassive 表示从业务响应中被动采集额度。
	ModePassive
	// ModePerKey 表示逐个 key 查询额度。
	ModePerKey
	// ModeAccount 表示按渠道账户查询额度。
	ModeAccount
)

// Definition 保存来源的查询方式与 keypool 专属行为。
type Definition struct {
	Kind                 string
	Mode                 Mode
	SubscriptionCooldown bool
}

var definitions = [...]Definition{
	{Kind: KindNone, Mode: ModeNone},
	{Kind: KindClaudeOAuth, Mode: ModePassive, SubscriptionCooldown: true},
	{Kind: KindGLMPlan, Mode: ModePerKey},
	{Kind: KindMiniMaxPlan, Mode: ModePerKey},
	{Kind: KindMiMoPlan, Mode: ModePerKey},
	{Kind: KindOpenCodeGo, Mode: ModePerKey},
	{Kind: KindVolcArk, Mode: ModeAccount},
}

// Lookup 按配置值查找额度源定义。
func Lookup(kind string) (Definition, bool) {
	for _, def := range definitions {
		if def.Kind == kind {
			return def, true
		}
	}
	return Definition{}, false
}

// Declaration 返回配置错误信息使用的额度源值域。
func Declaration() string {
	kinds := make([]string, len(definitions))
	for i, def := range definitions {
		kinds[i] = def.Kind
	}
	return strings.Join(kinds, "|")
}
