// Package store 承载 SQLite 存取：打开(pragma)、embed 迁移执行与 repo 方法。
// store 依赖方向只出不进(消费方:admin/auth/balance/breakglass/control/metering/quota/ratelimit/semantic);
// 已应用的迁移文件禁改，修 schema 只追加新文件。
package store

import (
	"context"
	"database/sql"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"modernc.org/sqlite" // 纯 Go SQLite 驱动，CGO_ENABLED=0 可用；具名引入供约束冲突结果码判定。
)

//go:embed migrations/*.sql
var migrationsFS embed.FS

// Open 打开必要时创建的 SQLite 库并执行未应用迁移。
// pragma 随 DSN 传入：WAL、busy_timeout 5s、foreign_keys。
func Open(ctx context.Context, path string) (*sql.DB, error) {
	if dir := filepath.Dir(path); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o750); err != nil { //nolint:gosec // 路径来自运维配置的数据目录,非请求输入
			return nil, fmt.Errorf("store: 创建数据目录: %w", err)
		}
	}
	dsn := path + "?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)&_pragma=foreign_keys(ON)"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("store: 打开数据库: %w", err)
	}
	// 单文件库：连接复用同一句柄，规避多连接写锁竞争；读并发由 WAL 承担。
	db.SetMaxOpenConns(1)
	if err := db.PingContext(ctx); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("store: 连接数据库: %w", err)
	}
	if err := migrate(ctx, db); err != nil {
		_ = db.Close()
		return nil, err
	}
	return db, nil
}

// migrate 顺序执行未应用的迁移：单事务一文件，失败整体回滚并中止启动。
// 幂等：schema_migrations 已记录的版本跳过，重复打开与并发打开安全。
// 注意：账表由 0001 迁移的 DDL 逐字创建，禁在此预建，否则与迁移冲突；
// 执行器经 sqlite_master 探测其存在性。
func migrate(ctx context.Context, db *sql.DB) error {
	entries, err := fs.Glob(migrationsFS, "migrations/*.sql")
	if err != nil {
		return fmt.Errorf("store: 读取迁移清单: %w", err)
	}
	sort.Strings(entries) // 文件名 0001_init.sql 顺序编号，字典序即应用序。

	applied, err := appliedMigrations(ctx, db)
	if err != nil {
		return err
	}
	for _, name := range entries {
		if err := applyMigration(ctx, db, name, applied); err != nil {
			return err
		}
	}
	return nil
}

// appliedMigrations 读账表已应用版本；账表尚未建（首启）时返回空集。
func appliedMigrations(ctx context.Context, db *sql.DB) (map[int64]bool, error) {
	applied := map[int64]bool{}
	var accountExists int
	// 首次打开时账表尚不存在，这里只探测不建表（建表归 0001 迁移 DDL）。
	if err := db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name='schema_migrations'`,
	).Scan(&accountExists); err != nil {
		return nil, fmt.Errorf("store: 探测迁移账表: %w", err)
	}
	if accountExists == 0 {
		return applied, nil
	}
	rows, err := db.QueryContext(ctx, `SELECT version FROM schema_migrations`)
	if err != nil {
		return nil, fmt.Errorf("store: 读迁移账: %w", err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var v int64
		if err := rows.Scan(&v); err != nil {
			return nil, fmt.Errorf("store: 扫迁移账: %w", err)
		}
		applied[v] = true
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: 遍历迁移账: %w", err)
	}
	return applied, nil
}

// applyMigration 单文件单事务应用；已记录版本跳过。
func applyMigration(ctx context.Context, db *sql.DB, name string, applied map[int64]bool) error {
	version, err := versionOf(name)
	if err != nil {
		return err
	}
	if applied[version] {
		return nil
	}
	body, err := fs.ReadFile(migrationsFS, name)
	if err != nil {
		return fmt.Errorf("store: 读迁移 %s: %w", name, err)
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("store: 开迁移事务 %s: %w", name, err)
	}
	if _, err := tx.ExecContext(ctx, string(body)); err != nil {
		_ = tx.Rollback()
		return fmt.Errorf("store: 应用迁移 %s: %w", name, err)
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO schema_migrations (version, applied_at) VALUES (?, ?)`,
		version, time.Now().UTC().Format(time.RFC3339)); err != nil {
		_ = tx.Rollback()
		return fmt.Errorf("store: 记迁移账 %s: %w", name, err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("store: 提交迁移 %s: %w", name, err)
	}
	return nil
}

// versionOf 从文件名取版本号(0001_init.sql → 1)；命名不合法即拒绝启动。
func versionOf(name string) (int64, error) {
	base := strings.TrimPrefix(filepath.Base(name), "migrations/")
	digits := base
	if i := strings.IndexByte(base, '_'); i >= 0 {
		digits = base[:i]
	}
	if digits == "" || digits == base && !strings.HasSuffix(base, ".sql") {
		return 0, fmt.Errorf("store: 迁移文件名不合法: %s", name)
	}
	var v int64
	for _, c := range digits {
		if c < '0' || c > '9' {
			return 0, fmt.Errorf("store: 迁移版本号非数字: %s", name)
		}
		v = v*10 + int64(c-'0')
	}
	if v <= 0 {
		return 0, fmt.Errorf("store: 迁移版本号须为正: %s", name)
	}
	return v, nil
}

// ---- repo ----

// APIKey api_keys 行的读侧形态，鉴权消费。TenantStatus 来自 JOIN tenants，
// 供鉴权层一并判定租户禁用；管控面冻结租户必须对数据面生效。
// ExpiresAt 可空，NULL 表示永不过期，见迁移 0006；过期判定由鉴权层以当前时钟执行。
// DisabledAt 可空，NULL 表示启用，见迁移 0009；可逆停用，吊销仍是唯一终态。
// MaxRequestCostCredits 单请求成本上界，见迁移 0010，0 表示不限。
type APIKey struct {
	ID                    string
	TenantID              string
	Name                  string
	KeyHash               string
	Prefix                string
	Status                string
	RPMLimit              int64
	TPMLimit              int64
	DailyQuotaCredits     int64
	Currency              string
	TenantStatus          string
	ExpiresAt             *time.Time
	DisabledAt            *time.Time
	MaxRequestCostCredits int64
	AllowedModels         []string // 模型别名白名单，见迁移 0013；nil/空 表示不限。
}

// ParseAllowlist 白名单列 JSON 解析，签发/查询/更新三侧共用：nil/空串 = 不限；
// 非法 JSON 按错误返回，宁可拒绝该 key，不放行语义不明的凭据；expires_at 损坏同此纪律。
func ParseAllowlist(raw sql.NullString) ([]string, error) {
	if !raw.Valid || raw.String == "" {
		return nil, nil
	}
	var out []string
	if err := json.Unmarshal([]byte(raw.String), &out); err != nil {
		return nil, fmt.Errorf("store: allowed_models 列非法: %w", err)
	}
	if len(out) == 0 {
		return nil, nil
	}
	return out, nil
}

// MarshalAllowlist 白名单列落库形态：空切片归一为 NULL，与不限等价，免双态漂移。
func MarshalAllowlist(allowed []string) any {
	if len(allowed) == 0 {
		return nil
	}
	b, err := json.Marshal(allowed)
	if err != nil { // []string 序列化不可失败；防御性兜底按 NULL 处理，即不限。
		return nil
	}
	return string(b)
}

// ErrNotFound 查无此行的哨兵错误，调用方以 errors.Is 判定。
var ErrNotFound = errors.New("store: 未找到")

// SQLite 约束冲突扩展结果码(SQLite 公开 ABI,见 sqlite.org/rescode.html):
// 1555 = SQLITE_CONSTRAINT_PRIMARYKEY,2067 = SQLITE_CONSTRAINT_UNIQUE。
// 不引 modernc.org/sqlite/lib 常量:该包是生成代码体量庞大,依赖面只保留驱动入口本身。
const (
	sqliteConstraintPrimaryKey = 1555
	sqliteConstraintUnique     = 2067
)

// isUniqueViolation 唯一键/主键冲突分类器:errors.As 到驱动错误按扩展结果码判定,
// 禁止字符串比对(错误文案非契约,且 admin/oauth 两处文案曾漂移)。已实测 v1.64.0
// 驱动经 sqlite3_step 直接返回扩展码;CHECK/NOT NULL(1299 等)不命中,不得伪装为「已存在」。
func isUniqueViolation(err error) bool {
	var se *sqlite.Error
	if !errors.As(err, &se) {
		return false
	}
	return se.Code() == sqliteConstraintUnique || se.Code() == sqliteConstraintPrimaryKey
}

// TenantIDByName 按租户名取 id，签发与管理命令解析 --tenant 用。
func TenantIDByName(ctx context.Context, db *sql.DB, name string) (string, error) {
	var id string
	err := db.QueryRowContext(ctx, `SELECT id FROM tenants WHERE name = ?`, name).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrNotFound
	}
	if err != nil {
		return "", fmt.Errorf("store: 查租户: %w", err)
	}
	return id, nil
}

// TenantStatusByName 按名称取租户状态；managed 下 key 签发必须命中快照目录且为 active。
func TenantStatusByName(ctx context.Context, db *sql.DB, name string) (string, error) {
	var status string
	err := db.QueryRowContext(ctx, `SELECT status FROM tenants WHERE name = ?`, name).Scan(&status)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrNotFound
	}
	if err != nil {
		return "", fmt.Errorf("store: 查租户状态: %w", err)
	}
	return status, nil
}

// TenantSemanticCacheEnabled 读租户语义缓存开关;租户行不存在归 ErrNotFound,
// 查询故障按错误返回,失败关闭(视作关闭)的兜底决策归调用方。
func TenantSemanticCacheEnabled(ctx context.Context, db *sql.DB, tenantID string) (bool, error) {
	var en int64
	err := db.QueryRowContext(ctx, `SELECT semantic_cache_enabled FROM tenants WHERE id = ?`, tenantID).Scan(&en)
	if errors.Is(err, sql.ErrNoRows) {
		return false, ErrNotFound
	}
	if err != nil {
		return false, fmt.Errorf("store: 查租户语义缓存开关: %w", err)
	}
	return en == 1, nil
}

// ProjectionCounts 服务只读投影的域计数(锦官投影 API 展示),四表单查一次取全。
type ProjectionCounts struct {
	Tenants       int64 // 租户全量(含禁用行)
	ActiveAPIKeys int64 // active 状态的 api_keys
	OAuthAccounts int64 // oauth_accounts 全量
	CacheEntries  int64 // semantic_cache 全量
}

// ServiceProjectionCounts 四表计数单查,替代散落 cmd 的裸 COUNT 拼接;
// 查询故障按错误返回,不吞错。
func ServiceProjectionCounts(ctx context.Context, db *sql.DB) (ProjectionCounts, error) {
	var c ProjectionCounts
	err := db.QueryRowContext(ctx, `SELECT
		(SELECT COUNT(*) FROM tenants),
		(SELECT COUNT(*) FROM api_keys WHERE status=?),
		(SELECT COUNT(*) FROM oauth_accounts),
		(SELECT COUNT(*) FROM semantic_cache)`, StatusActive).
		Scan(&c.Tenants, &c.ActiveAPIKeys, &c.OAuthAccounts, &c.CacheEntries)
	if err != nil {
		return ProjectionCounts{}, fmt.Errorf("store: 服务投影计数: %w", err)
	}
	return c, nil
}

// GetAPIKeyByHash 按 sha256 hex 查 key；吊销行也返回，启用与否由调用方按 Status/TenantStatus 判定。
// expires_at 列损坏即非 RFC3339 时按查询错误返回，宁可拒绝该 key，不放行时间语义不明的凭据。
func GetAPIKeyByHash(ctx context.Context, db *sql.DB, hash string) (*APIKey, error) {
	row := db.QueryRowContext(ctx, `SELECT k.id, k.tenant_id, k.name, k.key_hash, k.prefix, k.status,
		k.rpm_limit, k.tpm_limit, k.daily_quota_credits, k.currency, IFNULL(t.status,''), k.expires_at, k.disabled_at,
		k.max_request_cost_credits, k.allowed_models
		FROM api_keys k LEFT JOIN tenants t ON t.id = k.tenant_id
		WHERE k.key_hash = ?`, hash)
	var k APIKey
	var exp, dis, allow sql.NullString
	err := row.Scan(&k.ID, &k.TenantID, &k.Name, &k.KeyHash, &k.Prefix, &k.Status,
		&k.RPMLimit, &k.TPMLimit, &k.DailyQuotaCredits, &k.Currency, &k.TenantStatus, &exp, &dis,
		&k.MaxRequestCostCredits, &allow)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("store: 查 api_key: %w", err)
	}
	allowed, perr := ParseAllowlist(allow)
	if perr != nil {
		return nil, fmt.Errorf("store: api_key %s: %w", k.Prefix, perr)
	}
	k.AllowedModels = allowed
	if exp.Valid && exp.String != "" {
		t, perr := time.Parse(time.RFC3339, exp.String)
		if perr != nil {
			return nil, fmt.Errorf("store: api_key %s expires_at 非法: %w", k.Prefix, perr)
		}
		k.ExpiresAt = &t
	}
	if dis.Valid && dis.String != "" {
		t, perr := time.Parse(time.RFC3339, dis.String)
		if perr != nil {
			return nil, fmt.Errorf("store: api_key %s disabled_at 非法: %w", k.Prefix, perr)
		}
		k.DisabledAt = &t
	}
	return &k, nil
}

// UsageRow usage_logs 单行，计量落账消费，字段与 DDL 一一对应。
type UsageRow struct {
	ID                  string // UUIDv7 主键，重复投递由 INSERT OR IGNORE 兜底幂等
	RequestID           string
	TenantID            string
	APIKeyID            string
	Provider            string
	ModelAlias          string
	UpstreamModel       string
	UpstreamKeyID       string // 该次消耗归属的上游池成员 ID(ADR-0029 归因列);空 = 未归因(NULL)
	Stream              bool
	Status              string // ok | error | client_cancel
	ErrorClass          string // 可空
	PromptTokens        int64
	CompletionTokens    int64
	ReasoningTokens     int64
	CachedTokens        int64
	VisionTokens        int64
	Estimated           bool
	CostCredits         int64
	Currency            string
	LatencyFirstTokenMs *int64 // 可空，未过首 token 的失败请求。
	LatencyTotalMs      int64
	CreatedAt           time.Time // UTC 序列化为 RFC3339
}

// InsertUsageBatch 单事务批量落库；重复主键忽略，作为背压重投的幂等兜底。
func InsertUsageBatch(ctx context.Context, db *sql.DB, rows []UsageRow) error {
	if len(rows) == 0 {
		return nil
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("store: 开计量事务: %w", err)
	}
	defer func() { _ = tx.Rollback() }() // Commit 后为 no-op
	stmt, err := tx.PrepareContext(ctx, `INSERT OR IGNORE INTO usage_logs (
		id, request_id, tenant_id, api_key_id, provider, model_alias, upstream_model, upstream_key_id,
		stream, status, error_class,
		prompt_tokens, completion_tokens, reasoning_tokens, cached_tokens, vision_tokens,
		estimated, cost_credits, currency, latency_first_token_ms, latency_total_ms, created_at)
		VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`)
	if err != nil {
		return fmt.Errorf("store: 预编译计量插入: %w", err)
	}
	defer func() { _ = stmt.Close() }()
	for _, r := range rows {
		stream := int64(0)
		if r.Stream {
			stream = 1
		}
		estimated := int64(0)
		if r.Estimated {
			estimated = 1
		}
		var firstToken any
		if r.LatencyFirstTokenMs != nil {
			firstToken = *r.LatencyFirstTokenMs
		}
		if _, err := stmt.ExecContext(ctx, r.ID, r.RequestID, r.TenantID, r.APIKeyID, r.Provider,
			r.ModelAlias, r.UpstreamModel, nullIfEmpty(r.UpstreamKeyID), stream, r.Status, nullIfEmpty(r.ErrorClass),
			r.PromptTokens, r.CompletionTokens, r.ReasoningTokens, r.CachedTokens, r.VisionTokens,
			estimated, r.CostCredits, r.Currency, firstToken, r.LatencyTotalMs,
			r.CreatedAt.UTC().Format(time.RFC3339)); err != nil {
			return fmt.Errorf("store: 写计量行 %s: %w", r.ID, err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("store: 提交计量事务: %w", err)
	}
	return nil
}

// SumCostToday 当日已耗成本(credit)聚合，配额判定读侧。
// 仅计 estimated=0 行，与 metering 对账口径一致；dayStartUTC 为当日零点，
// RFC3339 字符串序比较成立。
// tenantID 或 apiKeyID 为空时不按该维度过滤。
func SumCostToday(ctx context.Context, db *sql.DB, tenantID, apiKeyID, dayStartUTC string) (int64, error) {
	q := `SELECT COALESCE(SUM(cost_credits),0) FROM usage_logs
		WHERE estimated = 0 AND created_at >= ?`
	args := []any{dayStartUTC}
	if tenantID != "" {
		q += ` AND tenant_id = ?`
		args = append(args, tenantID)
	}
	if apiKeyID != "" {
		q += ` AND api_key_id = ?`
		args = append(args, apiKeyID)
	}
	var total int64
	if err := db.QueryRowContext(ctx, q, args...).Scan(&total); err != nil {
		return 0, fmt.Errorf("store: 日成本聚合: %w", err)
	}
	return total, nil
}

// nullIfEmpty 空串转 NULL，用于 error_class 等可空 TEXT 列。
func nullIfEmpty(s string) any {
	if s == "" {
		return nil
	}
	return s
}
