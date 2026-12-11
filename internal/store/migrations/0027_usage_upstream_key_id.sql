-- 计量归因列(ADR-0029):落账行归属实际使用的上游池成员;迁移前旧行 NULL,
-- 归因聚合只计非空行(NULL 不偏置任何成员)。纯增量列,可 drop 回滚。
ALTER TABLE usage_logs ADD COLUMN upstream_key_id TEXT;

CREATE INDEX IF NOT EXISTS idx_usage_logs_member_spend
	ON usage_logs (provider, upstream_key_id, created_at);
