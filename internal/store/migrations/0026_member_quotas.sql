-- 上游成员窗口额度档案(ADR-0029):quota 源声明渠道的逐成员窗口观测(剩余度+重置时刻),
-- 供池策略(remaining/soonest_reset)与订阅 429 证据冷却消费;volc-ark 账户级观测落
-- __account__ 哨兵行(与 aliyun-bss/volc-bss 余额源同纪律),不回写任何池成员。
-- 档案可再生(重观测即重建),可 drop 回滚,无数据迁移。
CREATE TABLE IF NOT EXISTS member_quotas (
	provider         TEXT NOT NULL,
	quota_kind       TEXT NOT NULL,      -- 来源 kind;同 member ID 在额度源热切换后不得复用旧源窗口
	member_id        TEXT NOT NULL,      -- 池成员 ID(key id 或 oauth 账号 id);账户级行为 __account__
	window_kind      TEXT NOT NULL,      -- 源侧窗口种类(5h/daily/weekly/monthly/rolling 等,归一后原样存)
	remaining_milli  INTEGER NOT NULL,   -- 剩余度,万分比(100000=100%);整数纪律,展示层除 1000 得百分比
	reset_at         TEXT,               -- 可空:重置时刻 RFC3339 UTC;无重置字段源(MiMo)为 NULL
	observed_at      TEXT NOT NULL,      -- 观测时刻 RFC3339 UTC(新鲜期判定基准)
	source           TEXT NOT NULL CHECK (source IN ('passive','active')),
	updated_at       TEXT NOT NULL,
	PRIMARY KEY (provider, member_id, window_kind)
);
