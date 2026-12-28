// 小米 MiMo Token Plan 逐 key 套餐查询(官方 credits-get API 文档 + cc-switch 模板实证):
// GET {origin}/v1/platform/token_plan,Bearer Token Plan 专属 key(专属 base_url,如
// token-plan-cn.xiaomimimo.com)。响应 {object:"token_plan", plan_code,
// period:{end_at:"YYYY-MM-DD HH:mm:ss" UTC},
// quota:{remaining_credits,total_credits,used_credits}};end_at 是套餐周期结束时刻。
// 钱包余额端点 v1/platform/balance(现金/赠金/信控)归 provider-balance-alerting 值域,
// 不在本能力(ADR-0029 证据门控)。
package quota

import (
	"context"
	"net/http"
	"time"

	"github.com/solvela/muniu/internal/obskit"
)

type mimoQuerier struct {
	endpoint string
	client   *http.Client
}

type mimoResp struct {
	Object   string `json:"object"`
	PlanCode string `json:"plan_code"`
	Period   struct {
		EndAt string `json:"end_at"`
	} `json:"period"`
	Quota struct {
		RemainingCredits int64 `json:"remaining_credits"`
		TotalCredits     int64 `json:"total_credits"`
		UsedCredits      int64 `json:"used_credits"`
	} `json:"quota"`
}

func mimoResetAt(value string) time.Time {
	if value == "" {
		return time.Time{}
	}
	t, err := time.ParseInLocation("2006-01-02 15:04:05", value, time.UTC)
	if err != nil {
		return time.Time{}
	}
	return t.UTC()
}

// Query 逐 key 查询 Token Plan 余量;周期结束字段可解析时随套餐额度一并归一。
func (q *mimoQuerier) Query(ctx context.Context, key string) ([]Window, error) {
	var body mimoResp
	if err := obskit.FetchJSON(ctx, q.client, q.endpoint, key, "bearer", "quota", &body); err != nil {
		return nil, err
	}
	if body.Object != "token_plan" || body.PlanCode == "" {
		return nil, obskit.NewError(obskit.ClassParse, "quota: mimo 响应非 token_plan 形态(object=%q plan_code=%q)",
			body.Object, body.PlanCode)
	}
	total := body.Quota.TotalCredits
	if total <= 0 {
		return nil, obskit.NewError(obskit.ClassParse, "quota: mimo total_credits 非正(%d),不臆测剩余度", total)
	}
	rem := float64(body.Quota.RemainingCredits) / float64(total) * 100
	if rem < 0 || rem > 100 {
		return nil, obskit.NewError(obskit.ClassParse, "quota: mimo 剩余度越界(%d/%d)", body.Quota.RemainingCredits, total)
	}
	return []Window{{Kind: "plan", RemainingPercent: rem, ResetAt: mimoResetAt(body.Period.EndAt)}}, nil
}
