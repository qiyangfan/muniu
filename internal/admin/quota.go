// ---- quotas 套餐额度观测 ----
// 单只读端点:渠道→成员→窗口(种类/剩余百分比/重置/观测时刻/来源/陈旧态)。
// 陈旧态与池侧调度同一判定源(keypool.ValidWindow):观测超新鲜期或重置已过即陈旧,
// 视同无档案——管理面如实透出调度视角,不做第二套口径。
package admin

import (
	"net/http"
	"sort"
	"time"

	"github.com/solvela/muniu/internal/config"
	"github.com/solvela/muniu/internal/keypool"
	"github.com/solvela/muniu/internal/protocol"
	"github.com/solvela/muniu/internal/store"
)

type quotaWindowView struct {
	Kind             string  `json:"kind"`
	RemainingPercent float64 `json:"remaining_percent"`
	ResetAt          string  `json:"reset_at,omitempty"`
	ObservedAt       string  `json:"observed_at"`
	Source           string  `json:"source"`
	Stale            bool    `json:"stale"`
}

type quotaMemberView struct {
	MemberID string            `json:"member_id"`
	Windows  []quotaWindowView `json:"windows"`
}

type quotaProviderView struct {
	Name    string            `json:"name"`
	Kind    string            `json:"kind"`
	Members []quotaMemberView `json:"members"`
}

// quotaWindowFromRow 存储档案行 → 管理面视图;陈旧判定直接复用池侧函数。
func quotaWindowFromRow(row store.MemberQuotaRow, now time.Time) quotaWindowView {
	obs := keypool.WindowObs{
		Kind: row.WindowKind, RemainingPercent: float64(row.RemainingMilli) / 1000,
		ResetAt: row.ResetAt, ObservedAt: row.ObservedAt, Source: row.Source,
	}
	view := quotaWindowView{
		Kind: row.WindowKind, RemainingPercent: obs.RemainingPercent,
		ObservedAt: row.ObservedAt.UTC().Format(time.RFC3339),
		Source:     row.Source, Stale: !keypool.ValidWindow(obs, now),
	}
	if !row.ResetAt.IsZero() {
		view.ResetAt = row.ResetAt.UTC().Format(time.RFC3339)
	}
	return view
}

// quotaMembers 按 member ID 与窗口种类排序,保证总览输出稳定。
func quotaMembers(rows []store.MemberQuotaRow, now time.Time) []quotaMemberView {
	byMember := make(map[string][]quotaWindowView)
	for _, row := range rows {
		byMember[row.MemberID] = append(byMember[row.MemberID], quotaWindowFromRow(row, now))
	}
	ids := make([]string, 0, len(byMember))
	for id := range byMember {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	out := make([]quotaMemberView, 0, len(ids))
	for _, id := range ids {
		windows := byMember[id]
		sort.Slice(windows, func(i, j int) bool { return windows[i].Kind < windows[j].Kind })
		out = append(out, quotaMemberView{MemberID: id, Windows: windows})
	}
	return out
}

// quotaOverview GET /admin/v1/quotas:零声明渠道不入列(观测面只呈现已声明事实)。
func quotaOverview(d Deps) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		providers := d.Providers
		if d.Topology != nil {
			if current, _ := d.Topology(); len(current) > 0 {
				providers = current
			}
		}
		out := make([]quotaProviderView, 0, len(providers))
		for _, provider := range providers {
			if provider.Quota == nil || provider.Quota.Kind == "" || provider.Quota.Kind == config.QuotaKindNone {
				continue
			}
			rows, err := store.LoadMemberQuotas(r.Context(), d.DB, provider.Name, provider.Quota.Kind)
			if err != nil {
				if d.Logger != nil {
					d.Logger.Error("额度总览读取失败", "provider", provider.Name, "error_detail", err.Error())
				}
				writeAdminError(w, r, 500, protocol.TypeInternal, "quota_overview_failed", "额度总览暂不可用")
				return
			}
			out = append(out, quotaProviderView{
				Name: provider.Name, Kind: provider.Quota.Kind,
				Members: quotaMembers(rows, time.Now()),
			})
		}
		writeJSON(w, 200, map[string]any{"providers": out})
	}
}
