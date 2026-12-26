// 所有价格先换算为网关本位币，保证不同币种模型共用同一配额口径。
package metering

import "math"

// SettlementCNY 和 SettlementUSD 是支持的本位币。
const (
	SettlementCNY = "CNY"
	SettlementUSD = "USD"
)

// ValidSettlement 本位币取值校验。
func ValidSettlement(s string) bool {
	return s == SettlementCNY || s == SettlementUSD
}

// ValidCurrency 报价币种取值域(与本位币同值域,语义不同:报价币种是价目原币种,
// 本位币是 credit 锚定);币种白名单单源此处,消除 cmd/admin/config 三处硬编码。
func ValidCurrency(s string) bool {
	return s == SettlementCNY || s == SettlementUSD
}

// DefaultSettlement 本位币缺省值(显式零值视为未配置,validate 与装配共用)。
const DefaultSettlement = SettlementCNY

// SettlePrice 报价价目 → 本位币价目：币种相同原样返回；异币种按汇率换算，
// 逐段独立 ceil，对供应商友好口径，宁多勿少。
// fxCnyPerUsdMilli 恒为 1 USD = fx/1000 CNY，如 7200 = 7.200，方向固定不取倒数。
// fxMilli ≤ 0 且币种不同 → 第二返回值 false，调用方 fail-fast，禁止静默混币种。
func SettlePrice(quote Pricing, settlement string, fxCnyPerUsdMilli int64) (Pricing, bool) {
	if quote.Currency == settlement || quote.Currency == "" {
		quote.Currency = settlement
		return quote, true
	}
	if fxCnyPerUsdMilli <= 0 {
		return Pricing{}, false
	}
	if !ValidSettlement(quote.Currency) || !ValidSettlement(settlement) {
		return Pricing{}, false
	}
	num, denom, ok := fxRatio(quote.Currency, settlement, fxCnyPerUsdMilli)
	if !ok {
		return Pricing{}, false
	}
	return scalePricing(quote, settlement, num, denom)
}

// fxRatio 返回换算乘数与除数：USD 报价→CNY 本位 = 乘汇率；CNY 报价→USD 本位 = 除汇率。
// 同币种已在调用方短路，剩余组合只有在币种非法时才会走到 false。
func fxRatio(from, to string, fxCnyPerUsdMilli int64) (num, denom int64, ok bool) {
	switch {
	case from == SettlementUSD && to == SettlementCNY:
		return fxCnyPerUsdMilli, 1000, true
	case from == SettlementCNY && to == SettlementUSD:
		return 1000, fxCnyPerUsdMilli, true
	default:
		return 0, 0, false
	}
}

// scalePricing 对四段价统一做 ceil(credits × num / denom) 换算并改写币种。
// 乘法溢出会生成负价格；任一段越界即拒绝整张价目。
func scalePricing(quote Pricing, settlement string, num, denom int64) (Pricing, bool) {
	if quote.InputCreditsPerM > math.MaxInt64/num ||
		quote.CachedInputCreditsPerM > math.MaxInt64/num ||
		quote.VisionInputCreditsPerM > math.MaxInt64/num ||
		quote.OutputCreditsPerM > math.MaxInt64/num {
		return Pricing{}, false
	}
	return Pricing{
		Currency:               settlement,
		InputCreditsPerM:       ceilDiv(quote.InputCreditsPerM*num, denom),
		CachedInputCreditsPerM: ceilDiv(quote.CachedInputCreditsPerM*num, denom),
		VisionInputCreditsPerM: ceilDiv(quote.VisionInputCreditsPerM*num, denom),
		OutputCreditsPerM:      ceilDiv(quote.OutputCreditsPerM*num, denom),
	}, true
}
