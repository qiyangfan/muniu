// OpenCode Go 逐 key 套餐查询(官方文档 opencode.ai/docs/console/go):
// GET {origin}/inference/go/v1/usage,Bearer key(Go/Go Plus 个人键或 service-account 键;
// Teams 任意成员键口径已文档化)。usage.{rolling,weekly,monthly} 各
// {status,percent,resetsAt}:percent 为已用口径整数 0-100(换算 100−),resetsAt 为
// ISO8601;rolling 即 5h 窗口(月额 20%,首用起算),weekly 周一 00:00 UTC 重置,
// monthly 按计费周期。HTTP 401 无效键 / 403 EntitlementError 由 obskit.FetchJSON 凭证类归类。
package quota

import (
	"context"
	"net/http"
	"time"

	"github.com/solvela/muniu/internal/obskit"
)

type openCodeQuerier struct {
	endpoint string
	client   *http.Client
}

type openCodeResp struct {
	Usage struct {
		Rolling *openCodeMeter `json:"rolling"`
		Weekly  *openCodeMeter `json:"weekly"`
		Monthly *openCodeMeter `json:"monthly"`
	} `json:"usage"`
}

type openCodeMeter struct {
	Status   string   `json:"status"`
	Percent  *float64 `json:"percent"`
	ResetsAt string   `json:"resetsAt"`
}

// openCodeWindow 单窗口换算:kind 映射 rolling→5h;percent 缺失/越界返回 nil(零副作用)。
// percent=0 保留 100% 剩余,但不采纳两参考实现均视为占位的 resetsAt。
func openCodeWindow(kind string, m *openCodeMeter) *Window {
	if m == nil || m.Percent == nil {
		return nil
	}
	rem, ok := parsePercent(*m.Percent)
	if !ok {
		return nil
	}
	w := &Window{Kind: kind, RemainingPercent: rem}
	if *m.Percent > 0 && m.ResetsAt != "" {
		if t, err := time.Parse(time.RFC3339, m.ResetsAt); err == nil {
			w.ResetAt = t
		}
	}
	return w
}

// Query 逐 key 查询 Go 三窗口。
func (q *openCodeQuerier) Query(ctx context.Context, key string) ([]Window, error) {
	var body openCodeResp
	if err := obskit.FetchJSON(ctx, q.client, q.endpoint, key, "bearer", "quota", &body); err != nil {
		return nil, err
	}
	var out []Window
	for _, e := range []struct {
		kind string
		m    *openCodeMeter
	}{
		{"5h", body.Usage.Rolling},
		{"weekly", body.Usage.Weekly},
		{"monthly", body.Usage.Monthly},
	} {
		if w := openCodeWindow(e.kind, e.m); w != nil {
			out = append(out, *w)
		}
	}
	if len(out) == 0 {
		return nil, obskit.NewError(obskit.ClassParse, "quota: opencode 无可解析窗口(待真机 fixture)")
	}
	return out, nil
}
