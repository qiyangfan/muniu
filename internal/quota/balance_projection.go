// remaining 策略的成员余额投影计算:快照余额按快照后已结算归因消耗衰减。
// 启动恢复与运行期刷新共用本入口,防两路径口径漂移(钱算错是最高级故障)。
package quota

import (
	"context"
	"database/sql"
	"log/slog"
	"time"

	"github.com/solvela/muniu/internal/keypool"
	"github.com/solvela/muniu/internal/store"
)

// MemberBalances 计算逐 key 有效余额投影:快照余额减去快照后该成员已结算消耗,
// 下限钳零;币种与本位币不一致或快照时间缺失时保留原快照值(与余额服务结算币种
// 守卫同一纪律)。任一成员衰减计算失败即整体失败,调用方保留旧投影。
func MemberBalances(ctx context.Context, db *sql.DB, settlement, provider string,
	logger *slog.Logger) (map[string]keypool.MemberBalanceProjection, error) {
	snapshots, err := store.ListBalanceSnapshots(ctx, db, provider)
	if err != nil {
		return nil, err
	}
	balances := make(map[string]keypool.MemberBalanceProjection, len(snapshots))
	for _, snapshot := range snapshots {
		if snapshot.KeyID == store.AccountKeyID || snapshot.BalanceCredits == nil {
			continue
		}
		credits, err := EffectiveBalance(ctx, db, settlement, provider, snapshot)
		if err != nil {
			return nil, err
		}
		balances[snapshot.KeyID] = keypool.MemberBalanceProjection{Credits: credits, Currency: snapshot.Currency}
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

// ReplaceMemberBalances 拉取并原子替换池的余额投影;失败保留旧投影,不提交半份。
// 启动恢复与运行期刷新共用(语义一致:池零接触直至完整快照就绪)。
func ReplaceMemberBalances(ctx context.Context, db *sql.DB, settlement, provider string,
	logger *slog.Logger, pool *keypool.Pool) {
	balances, err := MemberBalances(ctx, db, settlement, provider, logger)
	if err != nil {
		logger.Warn("余额投影刷新失败", "provider", provider, "error_detail", err.Error())
		return
	}
	pool.ReplaceMemberBalances(balances)
}
