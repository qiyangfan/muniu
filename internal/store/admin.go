// 管理 API 使用的租户与用量存取方法。
package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
	"uuid"
)

// Tenant 租户行，管理侧形态；JSON 字段 snake_case 供管理 API 输出。
type Tenant struct {
	ID                  string `json:"id"`
	Name                string `json:"name"`
	Status              string `json:"status"`
	DailyQuotaCredits   int64  `json:"daily_quota_credits"`
	TPMLimit            int64  `json:"tpm_limit"`
	SemanticCacheEnable bool   `json:"semantic_cache_enabled"`
	CreatedAt           string `json:"created_at"`
}

// ListTenants 租户列表，创建时间升序。
func ListTenants(ctx context.Context, db *sql.DB) ([]Tenant, error) {
	return listTenants(ctx, db, nil)
}

// ListTenantsByIDs 按 id 集合收敛的租户列表；空集合返回空集而非全量（失败关闭）。
func ListTenantsByIDs(ctx context.Context, db *sql.DB, ids []string) ([]Tenant, error) {
	if len(ids) == 0 {
		return []Tenant{}, nil
	}
	return listTenants(ctx, db, ids)
}

func listTenants(ctx context.Context, db *sql.DB, ids []string) ([]Tenant, error) {
	q := `SELECT id, name, status, daily_quota_credits, tpm_limit,
		semantic_cache_enabled, created_at FROM tenants`
	var args []any
	if len(ids) > 0 {
		//nolint:gosec // 占位符数量按切片长度生成,租户 id 全部经参数绑定
		q += ` WHERE id IN (` + placeholders(len(ids)) + `)`
		args = anyArgs(ids)
	}
	q += ` ORDER BY created_at`
	rows, err := db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("store: 列出租户: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []Tenant
	for rows.Next() {
		var t Tenant
		var en int64
		if err := rows.Scan(&t.ID, &t.Name, &t.Status, &t.DailyQuotaCredits, &t.TPMLimit, &en, &t.CreatedAt); err != nil {
			return nil, fmt.Errorf("store: 扫租户行: %w", err)
		}
		t.SemanticCacheEnable = en == 1
		out = append(out, t)
	}
	return out, rows.Err()
}

// ErrTenantNameExists 租户名唯一约束冲突哨兵,以业务类标记(管理面出口映射 400 可读文案);
// 与 oauth 侧 ErrOAuthAccountExists 同构,判定一律 errors.Is,禁止字符串比对。
var ErrTenantNameExists = errors.New("store: 租户名已存在")

// CreateTenant 创建租户，名称唯一。
func CreateTenant(ctx context.Context, db *sql.DB, name string) (string, error) {
	id := uuid.NewV7().String()
	_, err := db.ExecContext(ctx, `INSERT INTO tenants (id, name, created_at) VALUES (?,?,?)`,
		id, name, time.Now().UTC().Format(time.RFC3339))
	if err != nil {
		if isUniqueViolation(err) {
			// 名字进消息保持可读文案;哨兵供调用方 errors.Is 与业务类出口复用
			return "", MarkBusiness(fmt.Errorf("%w: %q", ErrTenantNameExists, name))
		}
		return "", fmt.Errorf("store: 创建租户: %w", err)
	}
	return id, nil
}

// UpdateTenantPatch 可更新字段，零值表示不动。
type UpdateTenantPatch struct {
	Status              string // active | disabled
	DailyQuotaCredits   *int64
	TPMLimit            *int64
	SemanticCacheEnable *bool
}

// UpdateTenant 按 id 更新租户；返回是否命中行。
func UpdateTenant(ctx context.Context, db *sql.DB, id string, p UpdateTenantPatch) (bool, error) {
	sets, args := []string{}, []any{}
	if p.Status != "" {
		if p.Status != StatusActive && p.Status != StatusDisabled {
			return false, MarkBusiness(fmt.Errorf("store: status 非法 %q", p.Status))
		}
		sets = append(sets, "status = ?")
		args = append(args, p.Status)
	}
	if p.DailyQuotaCredits != nil {
		sets = append(sets, "daily_quota_credits = ?")
		args = append(args, *p.DailyQuotaCredits)
	}
	if p.TPMLimit != nil {
		sets = append(sets, "tpm_limit = ?")
		args = append(args, *p.TPMLimit)
	}
	if p.SemanticCacheEnable != nil {
		v := int64(0)
		if *p.SemanticCacheEnable {
			v = 1
		}
		sets = append(sets, "semantic_cache_enabled = ?")
		args = append(args, v)
	}
	if len(sets) == 0 {
		// 空 patch 等价 no-op：自引用赋值保持行值不变，仍以命中行数区分 200/404，
		// 与 auth.UpdateKeyLimits 的 no-op 语义对齐，避免空 body 对存在租户误报 404。
		sets = append(sets, "status = status")
	}
	args = append(args, id)
	sqlText := fmt.Sprintf(`UPDATE tenants SET %s WHERE id = ?`, strings.Join(sets, ", ")) //nolint:gosec // SET 列名仅内部常量
	res, err := db.ExecContext(ctx, sqlText, args...)
	if err != nil {
		return false, fmt.Errorf("store: 更新租户: %w", err)
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

// APIKeyTenantByID 按 key id 查归属租户,管理面资源级范围判定用;不存在归 ErrNotFound。
func APIKeyTenantByID(ctx context.Context, db *sql.DB, id string) (string, error) {
	var tenantID string
	err := db.QueryRowContext(ctx, `SELECT tenant_id FROM api_keys WHERE id=?`, id).Scan(&tenantID)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrNotFound
	}
	if err != nil {
		return "", fmt.Errorf("store: 查 key 租户: %w", err)
	}
	return tenantID, nil
}

// ActiveAPIKeyTenantsByPrefix 按 prefix 查 active key 的租户集合(去重升序);
// 吊销是多行操作,范围判定必须覆盖所有命中行,任一越界即整体拒绝。
func ActiveAPIKeyTenantsByPrefix(ctx context.Context, db *sql.DB, prefix string) ([]string, error) {
	rows, err := db.QueryContext(ctx,
		`SELECT DISTINCT tenant_id FROM api_keys WHERE prefix=? AND status=? ORDER BY tenant_id`,
		prefix, StatusActive)
	if err != nil {
		return nil, fmt.Errorf("store: 查 prefix 租户: %w", err)
	}
	defer func() { _ = rows.Close() }()
	out := []string{}
	for rows.Next() {
		var tenantID string
		if err := rows.Scan(&tenantID); err != nil {
			return nil, err
		}
		out = append(out, tenantID)
	}
	return out, rows.Err()
}

// UsageDim 聚合维度。
type UsageDim string

// businessError 业务类错误标记，校验、冲突、不存在等可对管理员原样呈现的错误。
// 消息文本保持原样，仅供 admin 层区分 400 可读错误与 500 内部错误。
type businessError struct{ err error }

func (b businessError) Error() string { return b.err.Error() }
func (b businessError) Unwrap() error { return b.err }

// MarkBusiness 将错误标记为业务类，消息不变；导出供 auth 等同层包标记。
func MarkBusiness(err error) error { return businessError{err} }

// IsBusiness 判定是否业务类错误。
func IsBusiness(err error) bool {
	var b businessError
	return errors.As(err, &b)
}

// 聚合维度常量。
const (
	DimDay      UsageDim = "day"
	DimKey      UsageDim = "key"
	DimModel    UsageDim = "model"
	DimProvider UsageDim = "provider"
)

// UsagePoint 一个聚合桶：维度值与 token、成本、次数。json tag 是管理 API 对外契约，
// 缺失会以 Go 字段名输出 PascalCase，控制台与脚本全部读不到。
type UsagePoint struct {
	Dim              string `json:"dim"` // 天(YYYY-MM-DD)/ api_key_id / model_alias / provider
	Requests         int64  `json:"requests"`
	PromptTokens     int64  `json:"prompt_tokens"`
	CompletionTokens int64  `json:"completion_tokens"`
	VisionTokens     int64  `json:"vision_tokens"`
	CacheHits        int64  `json:"cache_hits"` // provider='semantic-cache' 的行数
	CostCredits      int64  `json:"cost_credits"`
}

// UsageAggregate 按维度与时间范围聚合 usage_logs，管理 API 用。
// from/to 为 RFC3339 UTC；estimated 行不参与成本口径，但计入请求数。
func UsageAggregate(ctx context.Context, db *sql.DB, dim UsageDim,
	from, to, tenantID, keyID string) ([]UsagePoint, error) {
	return usageAggregate(ctx, db, dim, from, to, tenantID, keyID, nil)
}

// UsageAggregateByTenants 绑定租户集内的聚合；空集合返回空集而非全量（失败关闭）。
func UsageAggregateByTenants(ctx context.Context, db *sql.DB, dim UsageDim,
	from, to string, tenantIDs []string, keyID string) ([]UsagePoint, error) {
	if len(tenantIDs) == 0 {
		return []UsagePoint{}, nil
	}
	return usageAggregate(ctx, db, dim, from, to, "", keyID, tenantIDs)
}

func usageAggregate(ctx context.Context, db *sql.DB, dim UsageDim,
	from, to, tenantID, keyID string, tenantIDs []string) ([]UsagePoint, error) {
	expr, err := usageDimExpr(dim)
	if err != nil {
		return nil, err
	}
	// expr 只来自 usageDimExpr 的白名单常量，不拼接外部输入。
	//nolint:gosec // expr 为白名单常量
	q := fmt.Sprintf(`SELECT %s AS dim, COUNT(*) AS reqs,
			COALESCE(SUM(prompt_tokens),0), COALESCE(SUM(completion_tokens),0),
			COALESCE(SUM(vision_tokens),0),
			COALESCE(SUM(CASE WHEN provider='semantic-cache' THEN 1 ELSE 0 END),0),
			COALESCE(SUM(CASE WHEN estimated=0 THEN cost_credits ELSE 0 END),0)
		FROM usage_logs WHERE created_at >= ? AND created_at <= ?`, expr)
	args := []any{from, to}
	if tenantID != "" {
		q += ` AND tenant_id = ?`
		args = append(args, tenantID)
	}
	if len(tenantIDs) > 0 {
		q += ` AND tenant_id IN (` + placeholders(len(tenantIDs)) + `)`
		args = append(args, anyArgs(tenantIDs)...)
	}
	if keyID != "" {
		q += ` AND api_key_id = ?`
		args = append(args, keyID)
	}
	q += ` GROUP BY dim ORDER BY dim`
	rows, err := db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("store: usage 聚合: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []UsagePoint
	for rows.Next() {
		var p UsagePoint
		if err := rows.Scan(&p.Dim, &p.Requests, &p.PromptTokens, &p.CompletionTokens,
			&p.VisionTokens, &p.CacheHits, &p.CostCredits); err != nil {
			return nil, fmt.Errorf("store: 扫聚合行: %w", err)
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// usageDimExpr 维度到聚合列表达式的白名单映射；未知维度按业务错误返回。
func usageDimExpr(dim UsageDim) (string, error) {
	switch dim {
	case DimDay:
		return `substr(created_at,1,10)`, nil
	case DimKey:
		return `api_key_id`, nil
	case DimModel:
		return `model_alias`, nil
	case DimProvider:
		return `provider`, nil
	default:
		return "", MarkBusiness(fmt.Errorf("store: 未知聚合维度 %q", dim))
	}
}
