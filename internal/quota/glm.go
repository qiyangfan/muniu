// GLM Coding Plan 逐 key 套餐查询(官方插件源码实证 zai-org/zai-coding-plugins
// glm-plan-usage/scripts/query-usage.mjs):GET {origin}/api/monitor/usage/quota/limit,
// 认证为裸 Authorization 值(不带 Bearer 前缀);CN(open.bigmodel.cn/dev.bigmodel.cn)
// 与国际(api.z.ai)同路径。响应 {data:{limits:[{type,unit,percentage,...}]}} 中
// percentage 为已用口径;TOKENS_LIMIT 的 unit=3 是 5h、unit=6 是 weekly,
// TIME_LIMIT 是 MCP 月窗(nextResetTime 毫秒)。缺 unit 的旧响应兼容映射为 5h;
// 未知显式 unit 跳过，未知 type 按小写透传。本端点非契约化 API,漂移零副作用兜底。
package quota

import (
	"context"
	"net/http"
	"strings"
	"time"

	"github.com/solvela/muniu/internal/obskit"
)

type glmQuerier struct {
	endpoint string
	client   *http.Client // 渠道出站代理 client;nil = 共享 obskit.DefaultHTTP
}

type glmResp struct {
	Limits []glmLimit `json:"limits"` // 官方插件支持 json.data 或顶层响应两种包裹
	Data   struct {
		Limits []glmLimit `json:"limits"`
	} `json:"data"`
}

type glmLimit struct {
	Type          string  `json:"type"`
	Unit          *int    `json:"unit"`
	Percentage    float64 `json:"percentage"`
	NextResetTime int64   `json:"nextResetTime"`
}

// glmKindNormalize 按已实测 unit 区分 GLM 周期;缺 unit 的旧响应兼容官方插件的
// TOKENS_LIMIT→5h 映射,带未知 unit 的已知类型不猜测。未知 type 小写透传。
func glmKindNormalize(t string, unit *int) string {
	switch t {
	case "TOKENS_LIMIT", "CREDIT_LIMIT":
		if unit == nil {
			return "5h"
		}
		switch *unit {
		case 3:
			return "5h"
		case 6:
			return "weekly"
		default:
			return ""
		}
	case "TIME_LIMIT":
		return "mcp-monthly"
	default:
		return strings.ToLower(t)
	}
}

// Query 逐 key 查询 GLM Coding Plan 窗口。nextResetTime 按毫秒 epoch 解析;端点未契约化,
// 未知显式 unit 跳过,未知 type 透传原名小写,解析异常不产出窗口以免污染号池。
func (q *glmQuerier) Query(ctx context.Context, key string) ([]Window, error) {
	var body glmResp
	if err := obskit.FetchJSON(ctx, q.client, q.endpoint, key, "rawAuth", "quota", &body); err != nil {
		return nil, err
	}
	limits := body.Data.Limits
	if limits == nil {
		limits = body.Limits
	}
	var out []Window
	for _, l := range limits {
		rem, ok := parsePercent(l.Percentage)
		if !ok {
			continue // 单项字段失义跳过,不影响其他窗口(零副作用纪律)
		}
		kind := glmKindNormalize(l.Type, l.Unit)
		if kind == "" {
			continue
		}
		w := Window{Kind: kind, RemainingPercent: rem}
		if l.NextResetTime > 0 {
			w.ResetAt = time.UnixMilli(l.NextResetTime).UTC()
		}
		out = append(out, w)

	}
	if len(out) == 0 {
		return nil, obskit.NewError(obskit.ClassParse, "quota: glm 无可解析窗口(端点形态可能漂移,待更新 conformance fixture)")
	}
	return out, nil
}
