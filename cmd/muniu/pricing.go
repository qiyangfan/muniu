// 价目纯策略（解析/换汇/建表/运行态记录重建）已下沉 internal/metering（pricing_build.go）；
// 本文件只留装配层的读侧视图转换：静态价目透出为管理面 GET /admin/v1/pricing 的
// yaml 来源行。metering 不 import admin（admin 反向依赖 metering），转换在此收口。
package main

import (
	"github.com/solvela/muniu/internal/admin"
	"github.com/solvela/muniu/internal/metering"
)

// staticPricingView 生成管理面读侧的 yaml 来源行视图。
func staticPricingView(defs map[string]metering.StaticPricing) map[string]admin.StaticEntry {
	out := make(map[string]admin.StaticEntry, len(defs))
	for alias, sp := range defs {
		wins := make([]admin.PricingWindowView, 0, len(sp.Specs))
		for _, spec := range sp.Specs {
			wins = append(wins, admin.PricingWindowView{
				Window:     metering.FormatClockMinutes(spec.StartMin) + "-" + metering.FormatClockMinutes(spec.EndMin),
				Multiplier: metering.FormatMultiplier(spec.BasisPoints),
			})
		}
		out[alias] = admin.StaticEntry{Def: sp.Def, Timezone: sp.Zone.String(), TimeWindows: wins}
	}
	return out
}
