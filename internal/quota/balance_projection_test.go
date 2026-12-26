// MemberBalances 对拍测试:钉住衰减口径的边界(币种不一致、时间缺失、消耗超余额、
// 账户级哨兵行、不可知余额、估算消耗排除)。启动恢复与运行刷新共用此单源,
// 行为漂移在此拦截。
package quota

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
	"time"

	"github.com/solvela/muniu/internal/store"
)

func openProjectionDB(t *testing.T) *sql.DB {
	t.Helper()
	db, err := store.Open(context.Background(), filepath.Join(t.TempDir(), "projection.db"))
	if err != nil {
		t.Fatalf("打开库: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func writeBalanceSnapshot(t *testing.T, db *sql.DB, s store.BalanceSnapshot) {
	t.Helper()
	if err := store.RecordBalanceSuccess(context.Background(), db, s); err != nil {
		t.Fatalf("写快照: %v", err)
	}
}

func insertAttributedUsage(t *testing.T, db *sql.DB, provider, keyID string, at time.Time, estimated bool, credits int64) {
	t.Helper()
	if err := store.InsertUsageBatch(context.Background(), db, []store.UsageRow{{
		ID: "u-" + keyID + at.Format("20060102150405.000000000"), RequestID: "r-" + t.Name(),
		TenantID: "t", APIKeyID: keyID, Provider: provider, ModelAlias: "m", UpstreamModel: "m",
		UpstreamKeyID: keyID,
		Status:        "ok", Estimated: estimated, CostCredits: credits,
		Currency: "CNY", CreatedAt: at,
	}}); err != nil {
		t.Fatalf("插 usage 行: %v", err)
	}
}

func TestMemberBalances_衰减口径边界(t *testing.T) {
	db := openProjectionDB(t)
	ctx := context.Background()
	asOf := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)

	writeBalanceSnapshot(t, db, store.BalanceSnapshot{
		Provider: "deepseek", KeyID: "key-a", Source: "manual",
		BalanceCredits: ptrInt64(1000), Currency: "CNY", AsOfAt: asOf, UpdatedAt: asOf,
	})
	// 快照后已结算消耗 300 计入;快照前/估算值排除
	insertAttributedUsage(t, db, "deepseek", "key-a", asOf.Add(-time.Hour), false, 5000)
	insertAttributedUsage(t, db, "deepseek", "key-a", asOf.Add(time.Hour), false, 300)
	insertAttributedUsage(t, db, "deepseek", "key-a", asOf.Add(2*time.Hour), true, 999)

	// 币种不一致:保留原快照值,不衰减
	writeBalanceSnapshot(t, db, store.BalanceSnapshot{
		Provider: "deepseek", KeyID: "key-usd", Source: "manual",
		BalanceCredits: ptrInt64(700), Currency: "USD", AsOfAt: asOf, UpdatedAt: asOf,
	})
	insertAttributedUsage(t, db, "deepseek", "key-usd", asOf.Add(time.Hour), false, 100)

	// 账户级哨兵行:不进逐 key 投影
	writeBalanceSnapshot(t, db, store.BalanceSnapshot{
		Provider: "deepseek", KeyID: store.AccountKeyID, Source: "aliyun-bss",
		BalanceCredits: ptrInt64(42), Currency: "CNY", AsOfAt: asOf, UpdatedAt: asOf,
	})

	got, err := MemberBalances(ctx, db, "CNY", "deepseek")
	if err != nil {
		t.Fatalf("MemberBalances: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("投影行数 = %d, 期望 2(账户级哨兵不入逐 key): %+v", len(got), got)
	}
	if got["key-a"].Credits != 700 {
		t.Fatalf("key-a 有效余额 = %d, 期望 1000-300=700", got["key-a"].Credits)
	}
	if got["key-usd"].Credits != 700 {
		t.Fatalf("key-usd 币种不一致应保留原快照 700, 实得 %d", got["key-usd"].Credits)
	}
	if got["key-a"].Currency != "CNY" || got["key-usd"].Currency != "USD" {
		t.Fatalf("币种投影失真: %+v", got)
	}
}

func TestMemberBalances_消耗超余额钳零(t *testing.T) {
	db := openProjectionDB(t)
	asOf := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	writeBalanceSnapshot(t, db, store.BalanceSnapshot{
		Provider: "glm", KeyID: "key-b", Source: "manual",
		BalanceCredits: ptrInt64(100), Currency: "CNY", AsOfAt: asOf, UpdatedAt: asOf,
	})
	insertAttributedUsage(t, db, "glm", "key-b", asOf.Add(time.Hour), false, 250)

	got, err := MemberBalances(context.Background(), db, "CNY", "glm")
	if err != nil {
		t.Fatalf("MemberBalances: %v", err)
	}
	if got["key-b"].Credits != 0 {
		t.Fatalf("超耗应钳零, 实得 %d", got["key-b"].Credits)
	}
}

func TestMemberBalances_快照时间缺失不衰减(t *testing.T) {
	db := openProjectionDB(t)
	writeBalanceSnapshot(t, db, store.BalanceSnapshot{
		Provider: "kimi", KeyID: "key-c", Source: "manual",
		BalanceCredits: ptrInt64(800), Currency: "CNY", AsOfAt: time.Time{}, UpdatedAt: time.Now(),
	})
	got, err := MemberBalances(context.Background(), db, "CNY", "kimi")
	if err != nil {
		t.Fatalf("MemberBalances: %v", err)
	}
	if got["key-c"].Credits != 800 {
		t.Fatalf("AsOfAt 零值应保留原快照, 实得 %d", got["key-c"].Credits)
	}
}

func ptrInt64(v int64) *int64 { return &v }

// TestRefreshMemberBalances_成功即回调 apply 收到完整投影且字段逐位转换。
func TestRefreshMemberBalances_成功即回调(t *testing.T) {
	db := openProjectionDB(t)
	asOf := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	writeBalanceSnapshot(t, db, store.BalanceSnapshot{
		Provider: "glm", KeyID: "key-r", Source: "manual",
		BalanceCredits: ptrInt64(1000), Currency: "CNY", AsOfAt: asOf, UpdatedAt: asOf,
	})

	var got map[string]MemberBalance
	RefreshMemberBalances(context.Background(), db, "CNY", "glm", testQuotaLogger(),
		func(balances map[string]MemberBalance) { got = balances })
	if got == nil {
		t.Fatal("查询成功必须回调 apply(池等待完整快照替换)")
	}
	if got["key-r"].Credits != 1000 || got["key-r"].Currency != "CNY" {
		t.Fatalf("投影字段漂移: %+v", got["key-r"])
	}
}

// TestRefreshMemberBalances_失败零回调 查询失败仅留痕、不得回调 apply——
// 这是「池零接触直至完整快照就绪」的钱相关不变量;回调即把残缺投影提交进池。
func TestRefreshMemberBalances_失败零回调(t *testing.T) {
	db := openProjectionDB(t)
	_ = db.Close() // 关库使任何查询必败;t.Cleanup 的二次 Close 仅返回错误无副作用

	called := false
	RefreshMemberBalances(context.Background(), db, "CNY", "glm", testQuotaLogger(),
		func(map[string]MemberBalance) { called = true })
	if called {
		t.Fatal("查询失败不得回调 apply(池须保持旧投影)")
	}
}
