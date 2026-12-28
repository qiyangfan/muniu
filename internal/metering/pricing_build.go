// 价目装配域：人类可读 YAML 价目与运行态 model_pricing 记录到 PricingTable/ImagePrice
// 的全部纯策略（解析、换汇、时区、时段窗重建），装配期构建与管理面刷新共用，策略单源于此。
// YAML 的 config.Price 读取与「先算后落库再发布」的目录编排留在 cmd 装配层。
// 依赖方向：metering 可依赖 store（store 只被 metering/auth/tenant 消费），反向禁止。
package metering

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"

	"github.com/solvela/muniu/internal/store"
)

// StaticPricing 静态价目的运行态形态：缺省三段价、时区与倍率窗规格。
type StaticPricing struct {
	Def   Pricing
	Zone  *time.Location
	Specs []WindowSpec
}

// HumanPrice YAML 价目的字段镜像(config.Price 的人类可读形态)。metering 不 import
// config(config 反向依赖本包),装配层逐字段抄送后调 ParseStaticPricing。
type HumanPrice struct {
	Currency    string
	Input       string
	CachedInput string
	VisionInput string
	Output      string
	Timezone    string
	TimeWindows []HumanWindow
}

// HumanWindow 单条时段倍率窗的字段镜像(config.PriceWindow 的字段子集)。
type HumanWindow struct {
	Window     string
	Multiplier string
}

// ParseStaticPricing 解析单条静态价目：三段价、时区与倍率窗。
func ParseStaticPricing(alias string, pr HumanPrice) (StaticPricing, error) {
	inMicro, err := ParsePrice(pr.Input)
	if err != nil {
		return StaticPricing{}, fmt.Errorf("pricing[%s].input: %w", alias, err)
	}
	outMicro, err := ParsePrice(pr.Output)
	if err != nil {
		return StaticPricing{}, fmt.Errorf("pricing[%s].output: %w", alias, err)
	}
	cachedMicro, err := parseOptionalPrice(alias, "cached_input", pr.CachedInput)
	if err != nil {
		return StaticPricing{}, err
	}
	visionMicro, err := parseOptionalPrice(alias, "vision_input", pr.VisionInput)
	if err != nil {
		return StaticPricing{}, err
	}
	def := Pricing{
		Currency:               strings.ToUpper(pr.Currency),
		InputCreditsPerM:       inMicro,
		CachedInputCreditsPerM: cachedMicro,
		VisionInputCreditsPerM: visionMicro,
		OutputCreditsPerM:      outMicro,
	}
	zone := time.UTC
	if pr.Timezone != "" {
		zone, err = ParseZoneOffset(pr.Timezone)
		if err != nil {
			return StaticPricing{}, fmt.Errorf("pricing[%s].timezone: %w", alias, err)
		}
	}
	specs, err := ParseTimeWindows(alias, pr.TimeWindows)
	if err != nil {
		return StaticPricing{}, err
	}
	return StaticPricing{Def: def, Zone: zone, Specs: specs}, nil
}

// parseOptionalPrice 解析可选价目字段：空串表示走既有的缺省回落语义。
func parseOptionalPrice(alias, field, raw string) (int64, error) {
	if raw == "" {
		return 0, nil
	}
	v, err := ParsePrice(raw)
	if err != nil {
		return 0, fmt.Errorf("pricing[%s].%s: %w", alias, field, err)
	}
	return v, nil
}

// ParseTimeWindows 解析分时段倍率窗。
func ParseTimeWindows(alias string, windows []HumanWindow) ([]WindowSpec, error) {
	specs := make([]WindowSpec, 0, len(windows))
	for _, tw := range windows {
		s, e, err := ParseWindowMinutes(tw.Window)
		if err != nil {
			return nil, fmt.Errorf("pricing[%s]: %w", alias, err)
		}
		bp, err := ParseMultiplier(tw.Multiplier)
		if err != nil {
			return nil, fmt.Errorf("pricing[%s]: %w", alias, err)
		}
		specs = append(specs, WindowSpec{StartMin: s, EndMin: e, BasisPoints: bp})
	}
	return specs, nil
}

// FormatClockMinutes 当日分钟转 "HH:MM"；1440 输出 24:00，即窗口终点语义。
func FormatClockMinutes(m int) string {
	if m == 1440 {
		return "24:00"
	}
	return fmt.Sprintf("%02d:%02d", m/60, m%60)
}

// BuildPricingTables 合并静态与运行态价目，装配期与管理面刷新共用；调用方包装为目录并原子替换。
func BuildPricingTables(ctx context.Context,
	db *sql.DB, static map[string]StaticPricing, settlement string, fxCnyPerUsdMilli int64,
) (map[string]*PricingTable, error) {
	tables := make(map[string]*PricingTable, len(static))
	for alias, sp := range static {
		// 本位币结算：异币种报价按汇率一次换算，热路径零变化。
		def, ok := SettlePrice(sp.Def, settlement, fxCnyPerUsdMilli)
		if !ok {
			return nil, fmt.Errorf("pricing[%s] 报价币种 %s 与本位币 %s 不同且未配置 fx_usd_cny_milli", alias, sp.Def.Currency, settlement)
		}
		tbl, err := NewPricingTable(def, sp.Zone, sp.Specs)
		if err != nil {
			return nil, fmt.Errorf("pricing[%s]: %w", alias, err)
		}
		tables[alias] = tbl
	}
	rows, err := store.ListPricing(ctx, db)
	if err != nil {
		return nil, fmt.Errorf("读取运行态价目: %w", err)
	}
	for _, r := range rows {
		tbl, err := PricingTableFromRecord(r, settlement, fxCnyPerUsdMilli)
		if err != nil {
			return nil, err
		}
		tables[r.Alias] = tbl // DB 覆盖同别名 YAML
	}
	return tables, nil
}

// PricingTableFromRecord 运行态记录转价目表；管理面写入前已过校验，此处失败即数据损坏，拒绝启动或刷新。
func PricingTableFromRecord(
	r store.PricingRecord, settlement string, fxCnyPerUsdMilli int64,
) (*PricingTable, error) {
	if !ValidCurrency(r.Currency) {
		return nil, fmt.Errorf("pricing[%s] currency 非法 %q", r.Alias, r.Currency)
	}
	// 按汇率将原报价换算为本位币，保证配额汇总使用同一币种。
	def, ok := SettlePrice(PricingQuote(r), settlement, fxCnyPerUsdMilli)
	if !ok {
		return nil, fmt.Errorf("pricing[%s] 报价币种 %s 与本位币 %s 不同且未配置 fx_usd_cny_milli", r.Alias, r.Currency, settlement)
	}
	zone, err := pricingZone(r)
	if err != nil {
		return nil, err
	}
	specs, err := pricingWindows(r)
	if err != nil {
		return nil, err
	}
	tbl, err := NewPricingTable(def, zone, specs)
	if err != nil {
		return nil, fmt.Errorf("pricing[%s]: %w", r.Alias, err)
	}
	return tbl, nil
}

// PricingQuote 运行态记录 → 原始报价（未结算）。
func PricingQuote(r store.PricingRecord) Pricing {
	return Pricing{
		Currency:               r.Currency,
		InputCreditsPerM:       r.InputCredits,
		CachedInputCreditsPerM: r.CachedInputCredits,
		VisionInputCreditsPerM: r.VisionInputCredits,
		OutputCreditsPerM:      r.OutputCredits,
	}
}

// pricingZone 解析时区声明，缺省 UTC。
func pricingZone(r store.PricingRecord) (*time.Location, error) {
	if r.Timezone == "" {
		return time.UTC, nil
	}
	loc, err := ParseZoneOffset(r.Timezone)
	if err != nil {
		return nil, fmt.Errorf("pricing[%s] timezone: %w", r.Alias, err)
	}
	return loc, nil
}

// pricingWindows 重建时段窗；带外写入的越界倍率在此拦截。
func pricingWindows(r store.PricingRecord) ([]WindowSpec, error) {
	specs := make([]WindowSpec, 0, len(r.Windows))
	for _, w := range r.Windows {
		s, e, err := ParseWindowMinutes(w.Window)
		if err != nil {
			return nil, fmt.Errorf("pricing[%s]: %w", r.Alias, err)
		}
		// 手工改库等带外写入可能注入越界基点，重建时与 ParseMultiplier 同域断言。
		if w.BasisPoints <= 0 || w.BasisPoints > MaxScaleBp {
			return nil, fmt.Errorf("pricing[%s]: 时段窗倍率非法(bp=%d)", r.Alias, w.BasisPoints)
		}
		specs = append(specs, WindowSpec{StartMin: s, EndMin: e, BasisPoints: w.BasisPoints})
	}
	return specs, nil
}

// ImagePrices 运行态图价记录集换算本位币；单条非法即整体失败，脏数据不进目录。
func ImagePrices(rows map[string]store.ImagePricingRecord, settlement string, fx int64) (
	map[string]ImagePrice, error,
) {
	out := map[string]ImagePrice{}
	for alias, r := range rows {
		price := ImagePrice{Currency: r.Currency, DefaultCredits: r.DefaultCredits, Tiers: r.Tiers}
		p, err := SettleImagePrice(price, settlement, fx)
		if err != nil {
			return nil, err
		}
		out[alias] = p
	}
	return out, nil
}
