// MiniMax Token Plan 逐 key 查询:主路径 `GET {origin}/v1/token_plan/remains`(Magpie 与
// 更新版 MiniMax Code 客户端均使用);旧版官方 M Plan 文档路径作为形态/可用性回退:
// `GET {region}/backend/account/token_plan/remains_percent`。两者均 Bearer Subscription Key。
// Token Plan 响应给数值剩余百分比;旧响应给带 % 的已用字符串。model_remains[] 仅 general
// 约束模型, status 1/2 有限/耗尽、3 无额度。官方文档与客户端路径记录有差异,真实账号样本待补。
package quota

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/solvela/muniu/internal/obskit"
)

type miniMaxQuerier struct {
	endpoint         string
	fallbackEndpoint string
	client           *http.Client
}

func miniMaxEndpoint(baseURL string) string {
	return origin(baseURL) + "/v1/token_plan/remains"
}

// MiniMax Legacy 文档端点国内官方域为 api.minimax.cn;推理常用别名 api.minimaxi.com 映射到该域。
func miniMaxLegacyEndpoint(baseURL string) string {
	endpointOrigin := origin(baseURL)
	parsed, err := url.Parse(baseURL)
	if err != nil || !strings.EqualFold(parsed.Hostname(), "api.minimaxi.com") {
		return endpointOrigin + "/backend/account/token_plan/remains_percent"
	}
	host := "api.minimax.cn"
	if port := parsed.Port(); port != "" {
		host += ":" + port
	}
	return parsed.Scheme + "://" + host + "/backend/account/token_plan/remains_percent"
}

type miniMaxRemain struct {
	ModelName         string   `json:"model_name"`
	IntervalRemaining *float64 `json:"current_interval_remaining_percent"`
	IntervalUsed      string   `json:"current_interval_used_percent"`
	IntervalStatus    int      `json:"current_interval_status"`
	IntervalEnd       int64    `json:"end_time"`
	WeeklyRemaining   *float64 `json:"current_weekly_remaining_percent"`
	WeeklyUsed        string   `json:"current_weekly_used_percent"`
	WeeklyStatus      int      `json:"current_weekly_status"`
	WeeklyEnd         int64    `json:"weekly_end_time"`
}

type miniMaxResp struct {
	ModelRemains []miniMaxRemain `json:"model_remains"`
	BaseResp     struct {
		StatusCode *int   `json:"status_code"`
		StatusMsg  string `json:"status_msg"`
	} `json:"base_resp"`
}

// Token Plan 响应 schema 未完整公开;base_resp 缺省时仍由 model_remains 窗口校验有效性。
func miniMaxStatusError(resp miniMaxResp) error {
	if resp.BaseResp.StatusCode != nil && *resp.BaseResp.StatusCode != 0 {
		return obskit.NewError(obskit.ClassUpstream, "quota: minimax 业务错误 %d(%s)",
			*resp.BaseResp.StatusCode, resp.BaseResp.StatusMsg)
	}
	return nil
}

func miniMaxWindowRemaining(remaining *float64, used string) (float64, bool) {
	if remaining != nil {
		if *remaining < 0 || *remaining > 100 {
			return 0, false
		}
		return *remaining, true
	}
	return parsePercentString(used)
}

func miniMaxWindows(rows []miniMaxRemain) []Window {
	var out []Window
	for _, m := range rows {
		if m.ModelName != "general" {
			continue // video 等非编程模型额度不进入通用择号
		}
		if m.IntervalStatus == 1 || m.IntervalStatus == 2 {
			if rem, ok := miniMaxWindowRemaining(m.IntervalRemaining, m.IntervalUsed); ok {
				w := Window{Kind: "5h", RemainingPercent: rem, ResetAt: miniMaxMs(m.IntervalEnd)}
				out = append(out, w)
			}
		}
		if m.WeeklyStatus == 1 || m.WeeklyStatus == 2 {
			if rem, ok := miniMaxWindowRemaining(m.WeeklyRemaining, m.WeeklyUsed); ok {
				w := Window{Kind: "weekly", RemainingPercent: rem, ResetAt: miniMaxMs(m.WeeklyEnd)}
				out = append(out, w)
			}
		}
	}
	return out
}

// miniMaxMs 毫秒时间戳 → UTC;非正值返回 zero(缺字段/哨兵值零副作用)。
func miniMaxMs(ms int64) time.Time {
	if ms <= 0 {
		return time.Time{}
	}
	return time.UnixMilli(ms).UTC()
}

func miniMaxQueryEndpoint(ctx context.Context, client *http.Client, endpoint, key string) ([]Window, error) {
	var body miniMaxResp
	if err := obskit.FetchJSON(ctx, client, endpoint, key, "bearer", "quota", &body); err != nil {
		return nil, err
	}
	if err := miniMaxStatusError(body); err != nil {
		return nil, err
	}
	out := miniMaxWindows(body.ModelRemains)
	if len(out) == 0 {
		return nil, obskit.NewError(obskit.ClassParse, "quota: minimax 无可解析窗口")
	}
	return out, nil
}

func miniMaxCanFallback(ctx context.Context, err error) bool {
	if ctx.Err() != nil {
		return false
	}
	var oe *obskit.Error
	if !errors.As(err, &oe) {
		return false
	}
	switch oe.Class {
	case obskit.ClassParse, obskit.ClassNetwork, obskit.ClassHTTP, obskit.ClassTimeout:
		return true
	default:
		return false
	}
}

// Query 优先使用现行 Token Plan API;旧文档路径仅在网络/HTTP/响应形态失败时回退。
func (q *miniMaxQuerier) Query(ctx context.Context, key string) ([]Window, error) {
	windows, err := miniMaxQueryEndpoint(ctx, q.client, q.endpoint, key)
	if err == nil || q.fallbackEndpoint == "" || q.fallbackEndpoint == q.endpoint || !miniMaxCanFallback(ctx, err) {
		return windows, err
	}
	return miniMaxQueryEndpoint(ctx, q.client, q.fallbackEndpoint, key)
}
