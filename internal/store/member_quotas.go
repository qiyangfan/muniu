// 上游成员窗口额度档案存取(ADR-0029):upsert/单渠道加载/孤儿对账三件套。窗口档案由
// quota 评估循环与被动捕获写入,装配层加载后注入池;keypool 不 import store,行形态
// 在此定义,与 balance 族同一时间纪律(RFC3339 UTC 秒级截断)。
package store

import (
	"context"
	"database/sql"
	"fmt"
	"time"
)

// AccountQuotaMemberID 账户级观测(volc-ark)的哨兵成员 ID:不对应任何池成员,
// 仅总览与告警链消费,加载进池时被池侧未知 ID 过滤。
const AccountQuotaMemberID = "__account__"

// MemberQuotaRow 窗口档案行形态(与 keypool 解耦的存储侧投影)。
type MemberQuotaRow struct {
	QuotaKind      string
	MemberID       string
	WindowKind     string
	RemainingMilli int64     // 万分比 0..100000
	ResetAt        time.Time // zero = 源未提供重置时刻(NULL)
	ObservedAt     time.Time
	Source         string // passive | active
}

// UpsertMemberQuotas 单事务批量写窗口档案:同 (provider, quota kind, member, window kind) 覆盖,
// 其他窗口行不受影响(响应只含部分窗口时,缺失窗口保留原观测时刻并自然变陈旧)。
func UpsertMemberQuotas(ctx context.Context, db *sql.DB, provider, quotaKind string,
	rows []MemberQuotaRow, now time.Time) error {
	if len(rows) == 0 {
		return nil
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("store: 开档案事务: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	stmt, err := tx.PrepareContext(ctx, `INSERT INTO member_quotas
		(provider, quota_kind, member_id, window_kind, remaining_milli, reset_at, observed_at, source, updated_at)
		VALUES (?,?,?,?,?,?,?,?,?)
		ON CONFLICT(provider, member_id, window_kind) DO UPDATE SET
		quota_kind=excluded.quota_kind, remaining_milli=excluded.remaining_milli, reset_at=excluded.reset_at,
		observed_at=excluded.observed_at, source=excluded.source, updated_at=excluded.updated_at`)
	if err != nil {
		return fmt.Errorf("store: 预编译档案插入: %w", err)
	}
	defer func() { _ = stmt.Close() }()
	updatedAt := cooldownTime(now)
	for _, r := range rows {
		var reset any
		if !r.ResetAt.IsZero() {
			reset = cooldownTime(r.ResetAt)
		}
		if _, err := stmt.ExecContext(ctx, provider, quotaKind, r.MemberID, r.WindowKind,
			r.RemainingMilli, reset, cooldownTime(r.ObservedAt), r.Source, updatedAt); err != nil {
			return fmt.Errorf("store: 写档案行 %s/%s/%s: %w", provider, r.MemberID, r.WindowKind, err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("store: 提交档案事务: %w", err)
	}
	return nil
}

// LoadMemberQuotas 单渠道当前 source kind 的全量档案行(启动恢复);新鲜度判定在池侧。
// 过滤 quota_kind 防止同一成员/窗口在额度源热切换后复用旧来源观测。
func LoadMemberQuotas(ctx context.Context, db *sql.DB, provider, quotaKind string) ([]MemberQuotaRow, error) {
	rows, err := db.QueryContext(ctx, `SELECT quota_kind, member_id, window_kind, remaining_milli,
		reset_at, observed_at, source FROM member_quotas WHERE provider=? AND quota_kind=?`, provider, quotaKind)
	if err != nil {
		return nil, fmt.Errorf("store: 读档案行 %s: %w", provider, err)
	}
	defer func() { _ = rows.Close() }()
	var out []MemberQuotaRow
	for rows.Next() {
		var r MemberQuotaRow
		var reset, observed sql.NullString
		if err := rows.Scan(
			&r.QuotaKind, &r.MemberID, &r.WindowKind, &r.RemainingMilli,
			&reset, &observed, &r.Source,
		); err != nil {
			return nil, fmt.Errorf("store: 扫档案行 %s: %w", provider, err)
		}
		if reset.Valid && reset.String != "" {
			t, perr := time.Parse(time.RFC3339, reset.String)
			if perr != nil {
				return nil, fmt.Errorf("store: 档案重置时刻形态 %s/%s: %w", provider, r.MemberID, perr)
			}
			r.ResetAt = t
		}
		t, perr := time.Parse(time.RFC3339, observed.String)
		if perr != nil {
			return nil, fmt.Errorf("store: 档案观测时刻形态 %s/%s: %w", provider, r.MemberID, perr)
		}
		r.ObservedAt = t
		out = append(out, r)
	}
	return out, rows.Err()
}

// PruneMemberQuotas 孤儿对账:拓扑替换/源切换后清理非当前 quota kind 与 keep 之外的成员行;
// keep 含账户哨兵行与否由调用方按 quota 声明决定。
func PruneMemberQuotas(ctx context.Context, db *sql.DB, provider, quotaKind string, keep map[string]bool) error {
	if _, err := db.ExecContext(ctx, `DELETE FROM member_quotas WHERE provider=? AND quota_kind<>?`,
		provider, quotaKind); err != nil {
		return fmt.Errorf("store: 清理旧额度源档案 %s/%s: %w", provider, quotaKind, err)
	}
	rows, err := LoadMemberQuotas(ctx, db, provider, quotaKind)
	if err != nil {
		return err
	}
	for _, r := range rows {
		if keep[r.MemberID] {
			continue
		}
		if _, err := db.ExecContext(ctx, `DELETE FROM member_quotas
			WHERE provider=? AND member_id=?`, provider, r.MemberID); err != nil {
			return fmt.Errorf("store: 删孤儿档案行 %s/%s: %w", provider, r.MemberID, err)
		}
	}
	return nil
}

// MemberSpend 按渠道返回成员已结算消耗聚合(credit,ADR-0029 归因口径):只计
// upstream_key_id 非空且 estimated=0 的行——NULL 旧行不参与(least_used 与逐 key
// 衰减不因迁移前数据偏置任何成员),估算行排除与对账口径一致。
func MemberSpend(ctx context.Context, db *sql.DB, provider string) (map[string]int64, error) {
	rows, err := db.QueryContext(ctx, `SELECT upstream_key_id, COALESCE(SUM(cost_credits),0)
		FROM usage_logs
		WHERE provider=? AND upstream_key_id IS NOT NULL AND estimated=0
		GROUP BY upstream_key_id`, provider)
	if err != nil {
		return nil, fmt.Errorf("store: 成员消耗聚合 %s: %w", provider, err)
	}
	defer func() { _ = rows.Close() }()
	out := map[string]int64{}
	for rows.Next() {
		var id string
		var spend int64
		if err := rows.Scan(&id, &spend); err != nil {
			return nil, fmt.Errorf("store: 扫成员消耗 %s: %w", provider, err)
		}
		out[id] = spend
	}
	return out, rows.Err()
}

// MemberSpendSince 单成员自指定时刻起的已结算消耗聚合(credit,ADR-0029 归因口径):
// 逐 key 余额衰减按此口径,替代按渠道全域消耗近似(多 key 渠道每把 key 都被全域
// 消耗双计)。只计非空归因行(迁移前 NULL 旧行不参与,下次快照刷新后自然精确),
// 估算行排除与对账口径一致。
func MemberSpendSince(ctx context.Context, db *sql.DB, provider, keyID, sinceUTC string) (int64, error) {
	q := `SELECT COALESCE(SUM(cost_credits),0) FROM usage_logs
		WHERE provider = ? AND upstream_key_id = ? AND estimated = 0`
	args := []any{provider, keyID}
	if sinceUTC != "" {
		q += ` AND created_at > ?`
		args = append(args, sinceUTC)
	}
	var total int64
	if err := db.QueryRowContext(ctx, q, args...).Scan(&total); err != nil {
		return 0, fmt.Errorf("store: 成员快照后消耗聚合: %w", err)
	}
	return total, nil
}
