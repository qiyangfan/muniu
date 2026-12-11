// Claude OAuth 订阅窗口被动头捕获解析(ADR-0029):anthropic-ratelimit-unified-* 响应头
// 为逆向多源交叉证据(claudecodecamp 逆向复盘 + claude-pulse 汇总 + 社区交叉),
// 非官方文档化形态——按观察形态实现,漂移由「头缺失/解析失败零副作用」兜底。
// 头名与值形态:
//
//	anthropic-ratelimit-unified-5h-utilization   0-1 浮点(已用口径)
//	anthropic-ratelimit-unified-5h-reset         Unix epoch 秒
//	anthropic-ratelimit-unified-7d-utilization / -7d-reset  同上(7d 窗口)
//	anthropic-ratelimit-unified-status           allowed|exceeded|rate_limited
//	anthropic-ratelimit-unified-representative-claim  five_hour|seven_day|seven_day_opus|seven_day_sonnet
//
// 本解析只产出窗口档案事实,不参与错误分类(捕获点在 proxy 出站边界,经观察者接口入池)。
package quota

import (
	"net/http"
	"strconv"
	"strings"
	"time"
)

// unifiedHeader 前缀与窗口位(5h/7d;7d_opus/7d_sonnet 分模型窗口不进通用择号,
// 按设计只做展示口径,此处不解析)。
const unifiedHeaderPrefix = "anthropic-ratelimit-unified-"

// ParseUnifiedHeaders 从 anthropic oauth 出站响应头解析 5h/7d 窗口档案。
// 利用率为已用口径(0-1)→ 换算剩余 100−;头缺失或任一字段不可解析时该窗口跳过,
// 两窗口皆缺失返回空切片(调用方零覆写)。now 用于透传观测时刻语义由调用方携带,
// 本函数不注入时间(返回值不含 observed_at,与 Window 形态一致)。
func ParseUnifiedHeaders(h http.Header) []Window {
	var out []Window
	if w, ok := unifiedWindow("5h", h.Get(unifiedHeaderPrefix+"5h-utilization"),
		h.Get(unifiedHeaderPrefix+"5h-reset")); ok {
		out = append(out, w)
	}
	if w, ok := unifiedWindow("7d", h.Get(unifiedHeaderPrefix+"7d-utilization"),
		h.Get(unifiedHeaderPrefix+"7d-reset")); ok {
		out = append(out, w)
	}
	return out
}

// unifiedWindow 单窗口换算:utilization 必须在 [0,1];reset 为 epoch 秒,缺失允许
// (仅百分比档案)。status 头不参与档案(观测是事实记录,不做判定)。
func unifiedWindow(kind, utilization, reset string) (Window, bool) {
	utilization = strings.TrimSpace(utilization)
	if utilization == "" {
		return Window{}, false
	}
	u, err := strconv.ParseFloat(utilization, 64)
	if err != nil || u < 0 || u > 1 {
		return Window{}, false
	}
	w := Window{Kind: kind, RemainingPercent: (1 - u) * 100}
	if sec := strings.TrimSpace(reset); sec != "" {
		if v, err := strconv.ParseInt(sec, 10, 64); err == nil && v > 0 {
			w.ResetAt = time.Unix(v, 0).UTC()
		}
	}
	return w, true
}
