// 行状态词表对拍与新查询函数契约:词表漂移即状态机静默错乱,查询函数以真 SQLite 验证行语义。
package store

import (
	"context"
	"errors"
	"testing"
	"time"

	"uuid"
)

// TestStatus词表对拍 落库 status 词表常量与字面值逐键锁死:常量被误改(如 disabled→disable)
// 时存量行立即失配,对拍在 CI 即炸而非等运行期静默错乱。与 scope/CommandStatus 词表对拍同法。
func TestStatus词表对拍(t *testing.T) {
	got := map[string]string{
		StatusActive:   "",
		StatusDisabled: "",
		StatusRevoked:  "",
	}
	want := []string{"active", "disabled", "revoked"}
	if len(got) != len(want) {
		t.Fatalf("词表键数应 %d, got %d", len(want), len(want))
	}
	for _, k := range want {
		if _, ok := got[k]; !ok {
			t.Fatalf("词表缺键 %q", k)
		}
	}
	// oauth 账号表 active 与行状态词表同源(别名),漂移在此显式锁死
	if OAuthStatusActive != StatusActive {
		t.Fatalf("OAuthStatusActive 应与 StatusActive 同源: %q != %q", OAuthStatusActive, StatusActive)
	}
}

// TestTenantSemanticCacheEnabled 行语义:缺行归 ErrNotFound,开关 0/1 两态映射布尔。
func TestTenantSemanticCacheEnabled(t *testing.T) {
	db := openAdminDB(t)
	ctx := context.Background()

	if _, err := CreateTenant(ctx, db, "sw"); err != nil {
		t.Fatalf("创建租户: %v", err)
	}
	id, err := TenantIDByName(ctx, db, "sw")
	if err != nil {
		t.Fatalf("解析租户 id: %v", err)
	}
	if _, err := TenantSemanticCacheEnabled(ctx, db, "no-such-tenant"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("缺行应 ErrNotFound, got %v", err)
	}
	// 缺省行语义缓存关闭(创建时未开)
	if en, err := TenantSemanticCacheEnabled(ctx, db, id); err != nil || en {
		t.Fatalf("缺省应关闭: en=%v err=%v", en, err)
	}
	en := true
	if ok, err := UpdateTenant(ctx, db, id, UpdateTenantPatch{SemanticCacheEnable: &en}); err != nil || !ok {
		t.Fatalf("开缓存开关: %v %v", ok, err)
	}
	if en, err := TenantSemanticCacheEnabled(ctx, db, id); err != nil || !en {
		t.Fatalf("开启后应读到 true: en=%v err=%v", en, err)
	}
}

// TestServiceProjectionCounts 四表计数与真实行数对拍:状态过滤(active key 计数不含吊销/禁用)。
func TestServiceProjectionCounts(t *testing.T) {
	db := openAdminDB(t)
	ctx := context.Background()
	if _, err := CreateTenant(ctx, db, "pc"); err != nil {
		t.Fatalf("创建租户: %v", err)
	}
	tenantID, err := TenantIDByName(ctx, db, "pc")
	if err != nil {
		t.Fatalf("解析租户 id: %v", err)
	}
	now := time.Now().UTC().Format(time.RFC3339)
	for i, status := range []string{StatusActive, StatusActive, StatusRevoked} {
		if _, err := db.ExecContext(ctx, `INSERT INTO api_keys
			(id, tenant_id, name, key_hash, prefix, status, rpm_limit, created_at)
			VALUES (?,?,?,?,?,?,?,?)`,
			uuid.NewV7().String(), tenantID, "k"+string(rune('a'+i)), "hash-"+string(rune('a'+i)),
			"mk-pref"+string(rune('a'+i)), status, 60, now); err != nil {
			t.Fatalf("插 api_key: %v", err)
		}
	}
	c, err := ServiceProjectionCounts(ctx, db)
	if err != nil {
		t.Fatalf("投影计数: %v", err)
	}
	if c.Tenants < 1 || c.ActiveAPIKeys != 2 || c.OAuthAccounts != 0 || c.CacheEntries != 0 {
		t.Fatalf("计数失真(应只计 active key): %+v", c)
	}
}
