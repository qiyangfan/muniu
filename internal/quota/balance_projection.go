// remaining 策略的成员余额投影计算:快照余额按快照后已结算归因消耗衰减。
// 启动恢复与运行期刷新共用本入口,防两路径口径漂移(钱算错是最高级故障);
// 池写入经 apply 回调由装配层注入,本包不 import keypool(包文档契约)。
package quota

import (
	"context"
	"database/sql"
	"log/slog"
	"time"

	"github.com/solvela/muniu/internal/store"
)

// MemberBalance 单成员余额投影(与 keypool.MemberBalanceProjection 同值异型:
// 装配层负责转换入池,本包不依赖 keypool)。
type MemberBalance struct {
	Credits  int64
	Currency string
}

// MemberBalances 计算逐 key 有效余额投影:快照余额减去快照后该成员已结算消耗,
// 下限钳零;币种与本位币不一致或快照时间缺失时保留原快照值(与余额服务结算币种
// 守卫同一纪律)。任一成员衰减计算失败即整体失败,调用方保留旧投影。
func MemberBalances(ctx context.Context, db *sql.DB, settlement, provider string) (map[string]MemberBalance, error) {
	snapshots, err := store.ListBalanceSnapshots(ctx, db, provider)
	if err != nil {
		return nil, err
	}
	balances := make(map[string]MemberBalance, len(snapshots))
	for _, snapshot := range snapshots {
		if snapshot.KeyID == store.AccountKeyID || snapshot.BalanceCredits == nil {
			continue
		}
		credits, err := EffectiveBalance(ctx, db, settlement, provider, snapshot)
		if err != nil {
			return nil, err
		}
		balances[snapshot.KeyID] = MemberBalance{Credits: credits, Currency: snapshot.Currency}
	}
	return balances, nil
}

// EffectiveBalance 单成员快照余额衰减;余额服务刷新路径消费同一规则。
func EffectiveBalance(ctx context.Context, db *sql.DB, settlement, provider string,
	snapshot store.BalanceSnapshot) (int64, error) {
	credits := *snapshot.BalanceCredits
	if snapshot.Currency != settlement || snapshot.AsOfAt.IsZero() {
		return credits, nil
	}
	spend, err := store.MemberSpendSince(ctx, db, provider, snapshot.KeyID,
		snapshot.AsOfAt.UTC().Format(time.RFC3339))
	if err != nil {
		return 0, err
	}
	credits -= spend
	if credits < 0 {
		credits = 0
	}
	return credits, nil
}

// RefreshMemberBalances 拉取并计算余额投影,成功后交 apply 原子替换入池;
// 任一环节失败仅留痕、不回调,池保持旧投影(零接触直至完整快照就绪)。
// 启动恢复与运行期刷新共用(语义一致);apply 由装配层注入,本包不触 keypool。
func RefreshMemberBalances(ctx context.Context, db *sql.DB, settlement, provider string,
	logger *slog.Logger, apply func(map[string]MemberBalance)) {
	balances, err := MemberBalances(ctx, db, settlement, provider)
	if err != nil {
		logger.Warn("余额投影刷新失败", "provider", provider, "error_detail", err.Error())
		return
	}
	apply(balances)
}
