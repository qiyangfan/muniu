package admin

import (
	"context"
	"database/sql"
	"testing"

	"github.com/solvela/muniu/internal/auth"
	"github.com/solvela/muniu/internal/store"
)

var testAdminRoles = []string{auth.FederatedAdminRole}

// grantPrincipalScope 直调 store.PatchAdminPrincipalFields 折指针(生产零调用的
// store.SetAdminPrincipalScope 包装已删,覆盖等价)。
func grantPrincipalScope(t *testing.T, db *sql.DB, subject, scope string, ids []string) {
	t.Helper()
	if err := store.PatchAdminPrincipalFields(context.Background(), db, subject,
		store.AdminPrincipalPatch{Scope: &scope, TenantIDs: &ids}); err != nil {
		t.Fatal(err)
	}
}
