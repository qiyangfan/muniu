// member_quotas 往返与孤儿对账测试:upsert 覆盖语义、NULL 重置时刻、按成员清理保留
// 仍在配置的成员(含账户哨兵行由 keep 集决定)。
package store

import (
	"context"
	"testing"
	"time"
)

func TestMemberQuotas_往返与覆写(t *testing.T) {
	db := openTestStore(t)
	defer func() { _ = db.Close() }()
	ctx := context.Background()
	now := time.Now().UTC()

	err := UpsertMemberQuotas(ctx, db, "glm", "glm-plan", []MemberQuotaRow{
		{QuotaKind: "glm-plan", MemberID: "k1", WindowKind: "5h", RemainingMilli: 80000, ResetAt: now.Add(2 * time.Hour), ObservedAt: now, Source: "active"},
		{QuotaKind: "glm-plan", MemberID: "k1", WindowKind: "weekly", RemainingMilli: 40000, ObservedAt: now, Source: "active"}, // 无重置字段源
	}, now)
	if err != nil {
		t.Fatalf("写档案行: %v", err)
	}
	rows, err := LoadMemberQuotas(ctx, db, "glm", "glm-plan")
	if err != nil {
		t.Fatalf("读档案行: %v", err)
	}
	if len(rows) != 2 {
		t.Fatalf("应读回 2 行: %+v", rows)
	}
	byKind := map[string]MemberQuotaRow{}
	for _, r := range rows {
		byKind[r.WindowKind] = r
	}
	if byKind["5h"].RemainingMilli != 80000 || byKind["5h"].ResetAt.IsZero() {
		t.Fatalf("5h 行往返不符: %+v", byKind["5h"])
	}
	if !byKind["weekly"].ResetAt.IsZero() {
		t.Fatalf("无重置字段源应存 NULL: %+v", byKind["weekly"])
	}
	// 同 (member, kind) 覆写:5h 更新、weekly 保持
	later := now.Add(time.Hour)
	if err := UpsertMemberQuotas(ctx, db, "glm", "glm-plan", []MemberQuotaRow{
		{QuotaKind: "glm-plan", MemberID: "k1", WindowKind: "5h", RemainingMilli: 55000, ResetAt: now.Add(3 * time.Hour), ObservedAt: later, Source: "passive"},
	}, later); err != nil {
		t.Fatalf("覆写档案行: %v", err)
	}
	rows, _ = LoadMemberQuotas(ctx, db, "glm", "glm-plan")
	if len(rows) != 2 {
		t.Fatalf("覆写不得增行: %+v", rows)
	}
	for _, r := range rows {
		if r.WindowKind == "5h" && (r.RemainingMilli != 55000 || r.Source != "passive") {
			t.Fatalf("5h 行应被覆写: %+v", r)
		}
		if r.WindowKind == "weekly" && r.RemainingMilli != 40000 {
			t.Fatalf("weekly 行不得被误删/误改: %+v", r)
		}
	}
}

func TestMemberQuotas_孤儿对账(t *testing.T) {
	db := openTestStore(t)
	defer func() { _ = db.Close() }()
	ctx := context.Background()
	now := time.Now().UTC()
	// 额度源切换时 member/window key 相同的旧来源档案必须被清除。
	if err := UpsertMemberQuotas(ctx, db, "volc", "glm-plan", []MemberQuotaRow{
		{MemberID: "k1", WindowKind: "5h", RemainingMilli: 5_000, ObservedAt: now, Source: "active"},
	}, now); err != nil {
		t.Fatalf("写旧源档案: %v", err)
	}
	rows := []MemberQuotaRow{
		{QuotaKind: "volc-ark", MemberID: "k1", WindowKind: "5h", RemainingMilli: 90000, ObservedAt: now, Source: "active"},
		{QuotaKind: "volc-ark", MemberID: "k2", WindowKind: "5h", RemainingMilli: 10000, ObservedAt: now, Source: "active"},
		{QuotaKind: "volc-ark", MemberID: AccountQuotaMemberID, WindowKind: "5h", RemainingMilli: 70000, ObservedAt: now, Source: "active"},
		{QuotaKind: "volc-ark", MemberID: AccountQuotaMemberID, WindowKind: "weekly", RemainingMilli: 60000, ObservedAt: now, Source: "active"},
	}
	if err := UpsertMemberQuotas(ctx, db, "volc", "volc-ark", rows, now); err != nil {
		t.Fatalf("写档案行: %v", err)
	}
	// 拓扑移除 k2,保留 k1 与账户哨兵
	if err := PruneMemberQuotas(ctx, db, "volc", "volc-ark", map[string]bool{"k1": true, AccountQuotaMemberID: true}); err != nil {
		t.Fatalf("孤儿对账: %v", err)
	}
	got, err := LoadMemberQuotas(ctx, db, "volc", "volc-ark")
	if err != nil {
		t.Fatalf("读档案行: %v", err)
	}
	if len(got) != 3 {
		t.Fatalf("应保留 k1 与哨兵两窗口、清除 k2: %+v", got)
	}
	oldRows, err := LoadMemberQuotas(ctx, db, "volc", "glm-plan")
	if err != nil || len(oldRows) != 0 {
		t.Fatalf("源切换对账应清理旧 quota kind: %v %+v", err, oldRows)
	}
	for _, r := range got {
		if r.MemberID == "k2" {
			t.Fatalf("孤儿行未清除: %+v", r)
		}
	}
	// keep 不含哨兵时哨兵行同样清除(源摘除语义)
	if err := PruneMemberQuotas(ctx, db, "volc", "volc-ark", map[string]bool{"k1": true}); err != nil {
		t.Fatalf("哨兵对账: %v", err)
	}
	got, _ = LoadMemberQuotas(ctx, db, "volc", "volc-ark")
	if len(got) != 1 || got[0].MemberID != "k1" {
		t.Fatalf("源摘除后应仅剩 k1: %+v", got)
	}
}

func TestMemberSpend_归因聚合NULL不参与(t *testing.T) {
	db := openTestStore(t)
	defer func() { _ = db.Close() }()
	insert := func(keyID string, estimated int, credits int64) {
		t.Helper()
		_, err := db.ExecContext(context.Background(), `INSERT INTO usage_logs
			(id, request_id, tenant_id, api_key_id, provider, model_alias, upstream_model, upstream_key_id,
			 stream, status, latency_total_ms, cost_credits, estimated, created_at)
			VALUES (?, ?, 'default', 'k', 'p', 'm', 'm', ?, 0, 'ok', 1, ?, ?, '2026-12-11T12:00:00Z')`,
			"id-"+keyID+"-"+time.Now().Format("150405.000000000"), "req-"+keyID, nullIfEmpty(keyID), credits, estimated)
		if err != nil {
			t.Fatal(err)
		}
	}
	insert("k1", 0, 100)
	insert("k1", 0, 50)
	insert("k2", 0, 30)
	insert("k2", 1, 999) // 估算行不参与
	insert("", 0, 777)   // NULL 旧行(迁移前)不参与
	spend, err := MemberSpend(context.Background(), db, "p")
	if err != nil {
		t.Fatalf("成员消耗聚合: %v", err)
	}
	if spend["k1"] != 150 || spend["k2"] != 30 {
		t.Fatalf("归因聚合不符(估算行/NULL 行须排除): %+v", spend)
	}
	if _, ok := spend["k3"]; ok {
		t.Fatalf("未知成员不应出现: %+v", spend)
	}
}
