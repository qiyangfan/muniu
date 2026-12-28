// semantic_cache 表的存储与查询方法。
package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
	"uuid"
)

// CacheRow semantic_cache 行，读侧形态。
type CacheRow struct {
	ID             string
	TenantID       string
	Fingerprint    string
	ModelAlias     string
	Embedding      []byte
	Response       []byte // canonical chat 形态，供跨协议命中。
	NativeResponse []byte // 直通原始响应体，nil 表示翻译路径条目。
	NativeProto    string // 入站协议标签，messages 或 responses；空表示翻译路径条目。
	NativeForm     string // 表单标记(stream|nonstream)
	Hits           int64
	CreatedAt      time.Time
	ExpiresAt      time.Time
}

// cacheCols 为行查询共用的 SELECT 列清单。
const cacheCols = `id, tenant_id, fingerprint, model_alias, embedding, response,
		native_response, native_proto, native_form, hits, created_at, expires_at`

// UpsertCacheRowNative 写入或覆盖缓存条目，直通双存形态：canonical 加原生体、标签、表单。
func UpsertCacheRowNative(
	ctx context.Context,
	db *sql.DB,
	tenantID, fingerprint, modelAlias string,
	embedding, response, nativeResponse []byte,
	nativeProto, nativeForm string,
	ttl time.Duration,
) error {
	// 本表时间列用 RFC3339Nano：短 TTL 测试与亚秒边界需要亚秒精度。
	now := time.Now().UTC()
	_, err := db.ExecContext(ctx, `INSERT INTO semantic_cache
		(id, tenant_id, fingerprint, model_alias, embedding, response,
		 native_response, native_proto, native_form, hits, created_at, expires_at)
		VALUES (?,?,?,?,?,?,?,?,?,0,?,?)
		ON CONFLICT(tenant_id, fingerprint) DO UPDATE SET
		  embedding=excluded.embedding, response=excluded.response,
		  native_response=excluded.native_response, native_proto=excluded.native_proto,
		  native_form=excluded.native_form,
		  hits=0, created_at=excluded.created_at, expires_at=excluded.expires_at`,
		uuid.NewV7().String(), tenantID, fingerprint, modelAlias,
		embedding, response, nativeResponse, nativeProto, nativeForm,
		now.Format(time.RFC3339Nano),
		now.Add(ttl).Format(time.RFC3339Nano))
	if err != nil {
		return fmt.Errorf("store: 写语义缓存: %w", err)
	}
	return nil
}

// GetCacheByFingerprint 按租户与指纹精确查，过期行视为不存在。
func GetCacheByFingerprint(ctx context.Context, db *sql.DB,
	tenantID, fingerprint string, now time.Time) (*CacheRow, error) {
	row := db.QueryRowContext(ctx, `SELECT `+cacheCols+`
		FROM semantic_cache
		WHERE tenant_id = ? AND fingerprint = ? AND expires_at > ?`,
		tenantID, fingerprint, now.UTC().Format(time.RFC3339Nano))
	return scanCacheInto(row)
}

// GetCacheByID 按 id 查，用于向量 TopK 命中后回取。
func GetCacheByID(ctx context.Context, db *sql.DB, id string, now time.Time) (*CacheRow, error) {
	row := db.QueryRowContext(ctx, `SELECT `+cacheCols+`
		FROM semantic_cache WHERE id = ? AND expires_at > ?`, id, now.UTC().Format(time.RFC3339Nano))
	return scanCacheInto(row)
}

// TouchCacheHits 命中计数 +1。
func TouchCacheHits(ctx context.Context, db *sql.DB, id string) error {
	_, err := db.ExecContext(ctx, `UPDATE semantic_cache SET hits = hits + 1 WHERE id = ?`, id)
	return err
}

// DeleteCache 删除条目，用于 LRU 淘汰与清理。
func DeleteCache(ctx context.Context, db *sql.DB, id string) error {
	_, err := db.ExecContext(ctx, `DELETE FROM semantic_cache WHERE id = ?`, id)
	return err
}

// DeleteExpiredCache 删除全部已过期条目，返回删除行数。
// TTL 只在读取侧过滤，存储侧靠本调用回收，启动期调用一次即可防止表无限膨胀。
func DeleteExpiredCache(ctx context.Context, db *sql.DB, now time.Time) (int64, error) {
	res, err := db.ExecContext(ctx, `DELETE FROM semantic_cache WHERE expires_at <= ?`, now.UTC().Format(time.RFC3339Nano))
	if err != nil {
		return 0, fmt.Errorf("store: 清理过期语义缓存: %w", err)
	}
	n, _ := res.RowsAffected()
	return n, nil
}

// DeleteCacheByTenant 清空指定租户缓存，返回删除行数；tenant 为空时清空整表。
func DeleteCacheByTenant(ctx context.Context, db *sql.DB, tenant string) (int64, error) {
	query := `DELETE FROM semantic_cache`
	args := []any(nil)
	if tenant != "" {
		query += ` WHERE tenant_id = ?`
		args = append(args, tenant)
	}
	res, err := db.ExecContext(ctx, query, args...)
	if err != nil {
		return 0, fmt.Errorf("store: 清空语义缓存: %w", err)
	}
	n, _ := res.RowsAffected()
	return n, nil
}

// LoadCacheRows 启动加载全部未过期条目，索引内存态重启后由此重建。
func LoadCacheRows(ctx context.Context, db *sql.DB) ([]CacheRow, error) {
	rows, err := db.QueryContext(ctx, `SELECT `+cacheCols+`
		FROM semantic_cache WHERE expires_at > ? ORDER BY created_at`, time.Now().UTC().Format(time.RFC3339Nano))
	if err != nil {
		return nil, fmt.Errorf("store: 加载语义缓存: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []CacheRow
	for rows.Next() {
		r, err := scanCacheInto(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *r)
	}
	return out, rows.Err()
}

// scanCacheInto 扫描一行缓存条目，单行与多行共用；时间列为 RFC3339Nano。
// 时刻列损坏按错误返回(宁拒不放行),与 GetAPIKeyByHash 同一纪律,语义不明的行不得进缓存索引。
func scanCacheInto(scanner interface{ Scan(...any) error }) (*CacheRow, error) {
	var r CacheRow
	var created, expires string
	err := scanner.Scan(&r.ID, &r.TenantID, &r.Fingerprint, &r.ModelAlias, &r.Embedding, &r.Response,
		&r.NativeResponse, &r.NativeProto, &r.NativeForm, &r.Hits, &created, &expires)
	if err != nil {
		return nil, err
	}
	if r.CreatedAt, err = time.Parse(time.RFC3339Nano, created); err != nil {
		return nil, fmt.Errorf("store: 语义缓存 created_at 形态: %w", err)
	}
	if r.ExpiresAt, err = time.Parse(time.RFC3339Nano, expires); err != nil {
		return nil, fmt.Errorf("store: 语义缓存 expires_at 形态: %w", err)
	}
	return &r, nil
}

// CacheStatsRow 统计，供管理 API 使用。
type CacheStatsRow struct {
	Entries int64
	Hits    int64
}

// CacheStatsRowGet 统计：条数与累计命中。
func CacheStatsRowGet(ctx context.Context, db *sql.DB) (CacheStatsRow, error) {
	var s CacheStatsRow
	err := db.QueryRowContext(ctx, `SELECT COUNT(*), COALESCE(SUM(hits),0) FROM semantic_cache WHERE expires_at > ?`,
		time.Now().UTC().Format(time.RFC3339Nano)).Scan(&s.Entries, &s.Hits)
	if errors.Is(err, sql.ErrNoRows) {
		return s, nil
	}
	return s, err
}
