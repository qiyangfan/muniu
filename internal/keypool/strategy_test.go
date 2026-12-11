// 策略化调度测试(ADR-0029):weighted 缺省逐字节回归金标准、sequential/least_used/
// remaining/soonest_reset 选择语义、策略零状态机扰动、订阅 429 证据冷却。
// 时间外部注入,完全确定;突变验证见各用例注释。
package keypool

import (
	"testing"
	"time"
)

// strategyWindow 构造一条窗口观测(相对 now 的偏移表达);resetIn=0 表示源未提供重置
// 时刻(零值),负值 = 已过重置时刻的档案(过期过滤用例)。
func strategyWindow(kind string, remaining float64, resetIn, observedAgo time.Duration, now time.Time, source string) WindowObs {
	w := WindowObs{Kind: kind, RemainingPercent: remaining, ObservedAt: now.Add(-observedAgo), Source: source}
	if resetIn != 0 {
		w.ResetAt = now.Add(resetIn)
	}
	return w
}

func threeKeys() *Pool {
	return NewPool([]KeyInput{
		{ID: "A", Value: "va", Weight: 1},
		{ID: "B", Value: "vb", Weight: 1},
		{ID: "C", Value: "vc", Weight: 1},
	})
}

func pickN(p *Pool, now time.Time, n int) string {
	out := ""
	for i := 0; i < n; i++ {
		if k := p.Pick(now); k != nil {
			out += k.ID
		}
	}
	return out
}

func TestPick_weighted缺省逐字节等价(t *testing.T) {
	now := base
	// 场景1:同权重三键(金标准取自改动前实现,任何 WRR 行为变化即红)
	p := threeKeys()
	if got := pickN(p, now, 9); got != "ABCABCABC" {
		t.Fatalf("缺省 weighted 金标准不符: %s", got)
	}
	// 零值策略(未声明)与显式 weighted 同序列
	p0 := threeKeys()
	p0.strategy = ""
	if got := pickN(p0, now, 9); got != "ABCABCABC" {
		t.Fatalf("零值策略应与 weighted 一致: %s", got)
	}
	// 场景2:权重 3/1/1
	p2 := NewPool([]KeyInput{{ID: "A", Weight: 3}, {ID: "B", Weight: 1}, {ID: "C", Weight: 1}})
	if got := pickN(p2, now, 15); got != "AABACAABACAABAC" {
		t.Fatalf("weighted 3/1/1 金标准不符: %s", got)
	}
	// 场景3:EMA 让位后(B 两次通用失败)——有效权重叠加进 WRR 记账
	p3 := threeKeys()
	p3.Report(&Key{ID: "B"}, OutcomeFailure, now, 0)
	p3.Report(&Key{ID: "B"}, OutcomeFailure, now, 0)
	if got := pickN(p3, now, 12); got != "ACACACBACACA" {
		t.Fatalf("weighted EMA 金标准不符: %s", got)
	}
	// 显式 WithStrategy(weighted) 同样逐字节
	p4 := threeKeys().WithStrategy("weighted")
	if got := pickN(p4, now, 9); got != "ABCABCABC" {
		t.Fatalf("显式 weighted 金标准不符: %s", got)
	}
	// 非法策略值防御回落 weighted
	p5 := threeKeys().WithStrategy("fastest")
	if got := pickN(p5, now, 9); got != "ABCABCABC" {
		t.Fatalf("非法策略值应回落 weighted: %s", got)
	}
}

func TestPick_sequential语义(t *testing.T) {
	now := base
	p := threeKeys().WithStrategy("sequential")
	// 队首可用恒选中
	if got := pickN(p, now, 5); got != "AAAAA" {
		t.Fatalf("sequential 队首可用应恒选: %s", got)
	}
	// 队首限频冷却 → 顺延;恢复 → 回队首
	p.Report(&Key{ID: "A"}, OutcomeRateLimited, now, time.Hour)
	if got := pickN(p, now, 3); got != "BBB" {
		t.Fatalf("队首冷却应顺延第二把: %s", got)
	}
	p.Report(&Key{ID: "B"}, OutcomeRateLimited, now, time.Hour)
	if got := pickN(p, now, 2); got != "CC" {
		t.Fatalf("前两把冷却应顺延第三把: %s", got)
	}
	recovered := now.Add(2 * time.Hour)
	if got := pickN(p, recovered, 2); got != "AA" {
		t.Fatalf("队首恢复后应回队首: %s", got)
	}
	// 全部不可用返回 nil
	p3 := threeKeys().WithStrategy("sequential")
	p3.Report(&Key{ID: "A"}, OutcomeRateLimited, now, time.Hour)
	p3.Report(&Key{ID: "B"}, OutcomeRateLimited, now, time.Hour)
	p3.Report(&Key{ID: "C"}, OutcomeRateLimited, now, time.Hour)
	if k := p3.Pick(now); k != nil {
		t.Fatalf("全冷却应返回 nil: %v", k)
	}
}

func TestPick_leastUsed语义(t *testing.T) {
	now := base
	p := threeKeys().WithStrategy("least_used")
	// 全员无归因数据 → 兜底层按有效权重,与 weighted 同序列
	if got := pickN(p, now, 9); got != "ABCABCABC" {
		t.Fatalf("无归因数据应回落权重序列: %s", got)
	}
	// 归因消耗最少者优先
	p.SetMemberSpent("A", 100)
	p.SetMemberSpent("B", 300)
	if got := pickN(p, now, 5); got != "AAAAA" {
		t.Fatalf("最少消耗者应恒选直至反超: %s", got)
	}
	// 消耗反超后自然轮替
	p.SetMemberSpent("A", 500)
	if got := pickN(p, now, 3); got != "BBB" {
		t.Fatalf("消耗反超后应轮替: %s", got)
	}
	// NULL 归因不偏置:C 无归因数据,不得被视为已消耗 0 而压过 A(100)。
	// 突变验证:若把缺失计为 0,C 将胜出,本断言变红。
	p2 := threeKeys().WithStrategy("least_used")
	p2.SetMemberSpent("A", 100)
	if got := pickN(p2, now, 4); got != "AAAA" {
		t.Fatalf("归因缺失不得视为已消耗(应仍选有数据的最少者): %s", got)
	}
	// 并列按权重决胜
	p3 := NewPool([]KeyInput{
		{ID: "A", Value: "va", Weight: 2},
		{ID: "B", Value: "vb", Weight: 1},
		{ID: "C", Value: "vc", Weight: 1},
	}).WithStrategy("least_used")
	p3.SetMemberSpent("A", 100)
	p3.SetMemberSpent("B", 100)
	if got := pickN(p3, now, 3); got != "AAA" {
		t.Fatalf("并列应按权重决胜: %s", got)
	}
}

func TestPick_remaining语义(t *testing.T) {
	now := base
	p := threeKeys().WithStrategy("remaining")
	// 剩余度降序:A 80%、B 30% → A 恒选,B 仅在 A 不可用时
	p.RecordWindows("A", []WindowObs{strategyWindow("5h", 80, 2*time.Hour, time.Minute, now, SourceActive)})
	p.RecordWindows("B", []WindowObs{strategyWindow("5h", 30, 2*time.Hour, time.Minute, now, SourceActive)})
	if got := pickN(p, now, 4); got != "AAAA" {
		t.Fatalf("余量高者应优先: %s", got)
	}
	p.Report(&Key{ID: "A"}, OutcomeRateLimited, now, time.Hour)
	if got := pickN(p, now, 2); got != "BB" {
		t.Fatalf("A 不可用时 B 应被选中: %s", got)
	}
	// 多窗口取最紧:A{5h:90, weekly:40}=40 vs B{5h:30, weekly:90}=30 → A 优先
	p2 := threeKeys().WithStrategy("remaining")
	p2.RecordWindows("A", []WindowObs{
		strategyWindow("5h", 90, time.Hour, time.Minute, now, SourceActive),
		strategyWindow("weekly", 40, 3*24*time.Hour, time.Minute, now, SourceActive),
		strategyWindow("mcp-monthly", 0, time.Minute, time.Minute, now, SourceActive),
	})
	p2.RecordWindows("B", []WindowObs{
		strategyWindow("5h", 30, time.Hour, time.Minute, now, SourceActive),
		strategyWindow("weekly", 90, 3*24*time.Hour, time.Minute, now, SourceActive),
	})
	if got := pickN(p2, now, 3); got != "AAA" {
		t.Fatalf("多窗口应取最紧窗口(A 40%% vs B 30%%): %s", got)
	}
	// 余额代理:无档案成员按 余额÷渠道最大观测余额 排序(10 与 100 同币种)
	p3 := threeKeys().WithStrategy("remaining")
	p3.SetMemberBalance("A", 10, "CNY")
	p3.SetMemberBalance("B", 100, "CNY")
	if got := pickN(p3, now, 3); got != "BBB" {
		t.Fatalf("余额代理应高余额优先: %s", got)
	}
	// 币种不一致 → 代理失守,全渠道回落权重(与 cliff 判定同纪律)
	p4 := threeKeys().WithStrategy("remaining")
	p4.SetMemberBalance("A", 10, "CNY")
	p4.SetMemberBalance("B", 100, "USD")
	if got := pickN(p4, now, 9); got != "ABCABCABC" {
		t.Fatalf("币种混杂应回落权重序列: %s", got)
	}
	// 陈旧档案视同无档案:观测超出新鲜期 → 不参与排序。
	// 突变验证:去掉新鲜期过滤后,陈旧档案将驱动排序,本断言变红。
	p5 := threeKeys().WithStrategy("remaining")
	p5.RecordWindows("A", []WindowObs{strategyWindow("5h", 95, 2*time.Hour, 3*time.Hour, now, SourcePassive)})
	p5.RecordWindows("B", []WindowObs{strategyWindow("5h", 20, 2*time.Hour, time.Minute, now, SourceActive)})
	if got := pickN(p5, now, 3); got != "BBB" {
		t.Fatalf("陈旧档案应视同无档案(B 20%% 仍应优先于陈旧 A): %s", got)
	}
	// 已过重置时刻的档案视同无档案:窗口已滚动而未再观测,百分比重置皆失义。
	// 突变验证:去掉已过重置过滤后,过期档案将驱动排序,本断言变红。
	p6 := threeKeys().WithStrategy("remaining")
	p6.RecordWindows("A", []WindowObs{strategyWindow("5h", 95, -time.Hour, time.Minute, now, SourceActive)})
	p6.RecordWindows("B", []WindowObs{strategyWindow("5h", 20, time.Hour, time.Minute, now, SourceActive)})
	if got := pickN(p6, now, 3); got != "BBB" {
		t.Fatalf("已过重置档案应视同无档案: %s", got)
	}
	// 低剩余度零状态迁移:剩余 5% 的成员被选中后不进入任何冷却/禁用
	p7 := threeKeys().WithStrategy("remaining")
	p7.RecordWindows("A", []WindowObs{strategyWindow("5h", 5, time.Minute, time.Minute, now, SourceActive)})
	for i := 0; i < 5; i++ {
		k := p7.Pick(now)
		if k == nil || k.ID != "A" {
			t.Fatalf("低剩余度成员应被自然选中: %v", k)
		}
		p7.Report(k, OutcomeSuccess, now, 0)
	}
	if st := p7.StateOf("A", now); st != "healthy" {
		t.Fatalf("低剩余度不得触发状态迁移: %s", st)
	}
	// 无档案回落权重序列
	p8 := threeKeys().WithStrategy("remaining")
	if got := pickN(p8, now, 9); got != "ABCABCABC" {
		t.Fatalf("无档案应回落权重序列: %s", got)
	}
}

func TestPick_soonestReset语义(t *testing.T) {
	now := base
	p := threeKeys().WithStrategy("soonest_reset")
	// 最早未来重置优先:A 30min、B 3h → A 恒选
	p.RecordWindows("A", []WindowObs{strategyWindow("5h", 60, 30*time.Minute, time.Minute, now, SourceActive)})
	p.RecordWindows("B", []WindowObs{strategyWindow("5h", 20, 3*time.Hour, time.Minute, now, SourceActive)})
	if got := pickN(p, now, 4); got != "AAAA" {
		t.Fatalf("最早未来重置应优先: %s", got)
	}
	// 已过重置时刻不作排序键:C 档案重置已过 → 兜底层,不得被持续选中。
	// 突变验证:去掉已过重置过滤后,C 的过去时刻将恒早于 A/B,本断言变红。
	p.RecordWindows("C", []WindowObs{strategyWindow("5h", 99, -time.Minute, time.Minute, now, SourceActive)})
	if got := pickN(p, now, 4); got != "AAAA" {
		t.Fatalf("已过重置档案不得成为排序键: %s", got)
	}
	// 无档案/陈旧回落权重序列
	p2 := threeKeys().WithStrategy("soonest_reset")
	if got := pickN(p2, now, 9); got != "ABCABCABC" {
		t.Fatalf("无档案应回落权重序列: %s", got)
	}
	p3 := threeKeys().WithStrategy("soonest_reset")
	p3.RecordWindows("A", []WindowObs{strategyWindow("5h", 60, time.Hour, 3*time.Hour, now, SourcePassive)})
	if got := pickN(p3, now, 9); got != "ABCABCABC" {
		t.Fatalf("陈旧档案应回落权重序列: %s", got)
	}
	// GLM MCP 月额度不约束模型请求,不得进入 soonest_reset 的排序。
	p4 := threeKeys().WithStrategy("soonest_reset")
	p4.RecordWindows("A", []WindowObs{strategyWindow("mcp-monthly", 50, time.Minute, time.Minute, now, SourceActive)})
	p4.RecordWindows("B", []WindowObs{strategyWindow("mcp-monthly", 50, 2*time.Minute, time.Minute, now, SourceActive)})
	if got := pickN(p4, now, 9); got != "ABCABCABC" {
		t.Fatalf("仅 MCP 窗口不得驱动模型选号: %s", got)
	}
}

func TestStrategy_零状态机扰动(t *testing.T) {
	// 任意策略下同一成员经历 429/5xx/402/401:冷却/欠费/EMA/禁用与 weighted 完全一致
	now := base
	scenarios := []func(p *Pool){
		func(p *Pool) { p.Report(&Key{ID: "B"}, OutcomeRateLimited, now, 0) },
		func(p *Pool) { p.Report(&Key{ID: "B"}, OutcomeServerError, now, 0) },
		func(p *Pool) { p.Report(&Key{ID: "B"}, OutcomeCreditExhausted, now, 0) },
		func(p *Pool) { p.Report(&Key{ID: "B"}, OutcomeAuthFailed, now, 0) },
		func(p *Pool) {
			p.RecordWindows("B", []WindowObs{strategyWindow("5h", 50, time.Hour, time.Minute, now, SourceActive)})
		},
	}
	strategies := []string{"", "weighted", "sequential", "least_used", "remaining", "soonest_reset"}
	for si, apply := range scenarios {
		var ref, cur *Pool
		for _, s := range strategies {
			p := threeKeys()
			p.WithStrategy(s)
			apply(p)
			if ref == nil {
				ref = p
				continue
			}
			cur = p
			for _, id := range []string{"A", "B", "C"} {
				if got, want := cur.StateOf(id, now), ref.StateOf(id, now); got != want {
					t.Fatalf("场景%d 策略%q StateOf(%s)=%s 与 weighted=%s 不一致", si, s, id, got, want)
				}
				if got, want := cur.CooldownRemain(id, now), ref.CooldownRemain(id, now); got != want {
					t.Fatalf("场景%d 策略%q CooldownRemain(%s)=%v 与 weighted=%v 不一致", si, s, id, got, want)
				}
			}
		}
	}
}

func TestEvidenceRateCooldown_订阅429证据(t *testing.T) {
	now := base
	// 证据冷却:claude-oauth 渠道 + 5h 窗口 2h 后重置 + 无 Retry-After → 冷却至重置时刻
	// (2h > 30min 阶梯上限,证明上限可被证据突破)
	p := threeKeys().WithQuotaKind(QuotaKindClaudeOAuth)
	p.RecordWindows("A", []WindowObs{strategyWindow("5h", 95, 2*time.Hour, time.Minute, now, SourcePassive)})
	p.Report(&Key{ID: "A"}, OutcomeRateLimited, now, 0)
	if remain := p.CooldownRemain("A", now); remain < 119*time.Minute || remain > 2*time.Hour {
		t.Fatalf("证据冷却应至窗口重置时刻(≈2h): %v", remain)
	}
	// 其他成员不受影响
	if k := p.Pick(now); k == nil || k.ID != "B" {
		t.Fatalf("冷却成员应让位: %v", k)
	}
	// 带 Retry-After 仍以 Retry-After 优先
	p2 := threeKeys().WithQuotaKind(QuotaKindClaudeOAuth)
	p2.RecordWindows("A", []WindowObs{strategyWindow("5h", 95, 2*time.Hour, time.Minute, now, SourcePassive)})
	p2.Report(&Key{ID: "A"}, OutcomeRateLimited, now, 5*time.Minute)
	if remain := p2.CooldownRemain("A", now); remain != 5*time.Minute {
		t.Fatalf("带 Retry-After 应优先于证据(5min): %v", remain)
	}
	// 无档案回落 60s 指数阶梯
	p3 := threeKeys().WithQuotaKind(QuotaKindClaudeOAuth)
	p3.Report(&Key{ID: "A"}, OutcomeRateLimited, now, 0)
	if remain := p3.CooldownRemain("A", now); remain != 60*time.Second {
		t.Fatalf("无证据应回落 60s 阶梯: %v", remain)
	}
	// 陈旧/已过重置档案不作证据
	p4 := threeKeys().WithQuotaKind(QuotaKindClaudeOAuth)
	p4.RecordWindows("A", []WindowObs{strategyWindow("5h", 95, time.Hour, 3*time.Hour, now, SourcePassive)})
	p4.Report(&Key{ID: "A"}, OutcomeRateLimited, now, 0)
	if remain := p4.CooldownRemain("A", now); remain != 60*time.Second {
		t.Fatalf("陈旧档案不得作证据: %v", remain)
	}
	p5 := threeKeys().WithQuotaKind(QuotaKindClaudeOAuth)
	p5.RecordWindows("A", []WindowObs{strategyWindow("5h", 95, -time.Minute, time.Minute, now, SourcePassive)})
	p5.Report(&Key{ID: "A"}, OutcomeRateLimited, now, 0)
	if remain := p5.CooldownRemain("A", now); remain != 60*time.Second {
		t.Fatalf("已过重置档案不得作证据: %v", remain)
	}
	// 非 claude-oauth 渠道不启用证据( glm-plan 声明渠道行为与现状一致)
	p6 := threeKeys().WithQuotaKind("glm-plan")
	p6.RecordWindows("A", []WindowObs{strategyWindow("5h", 95, 2*time.Hour, time.Minute, now, SourceActive)})
	p6.Report(&Key{ID: "A"}, OutcomeRateLimited, now, 0)
	if remain := p6.CooldownRemain("A", now); remain != 60*time.Second {
		t.Fatalf("非 claude-oauth 渠道应走既有阶梯: %v", remain)
	}
	// 档案存在但源未声明 quota → 同样阶梯(装配缺回落)
	p7 := threeKeys()
	p7.RecordWindows("A", []WindowObs{strategyWindow("5h", 95, 2*time.Hour, time.Minute, now, SourcePassive)})
	p7.Report(&Key{ID: "A"}, OutcomeRateLimited, now, 0)
	if remain := p7.CooldownRemain("A", now); remain != 60*time.Second {
		t.Fatalf("未声明 quota 源应走既有阶梯: %v", remain)
	}
	// GLM MCP 窗口不是模型推理额度,不作为订阅 429 的重置证据。
	p8 := threeKeys().WithQuotaKind(QuotaKindClaudeOAuth)
	p8.RecordWindows("A", []WindowObs{strategyWindow("mcp-monthly", 95, 2*time.Hour, time.Minute, now, SourcePassive)})
	p8.Report(&Key{ID: "A"}, OutcomeRateLimited, now, 0)
	if remain := p8.CooldownRemain("A", now); remain != 60*time.Second {
		t.Fatalf("MCP 窗口不得触发模型 429 证据冷却: %v", remain)
	}
	// 证据零错误分类扰动:错误类与换道由调用方判定,本处只验池记忆——
	// 冷却中成员 StateOf=cooldown 且可用性过滤生效(上面已验 B 让位)
}

func TestEvidenceRateCooldown_重启经持久化恢复(t *testing.T) {
	now := base
	p := threeKeys().WithQuotaKind(QuotaKindClaudeOAuth)
	sink := &captureSink{}
	p.WithSink("claude", sink)
	p.RecordWindows("A", []WindowObs{strategyWindow("5h", 95, 2*time.Hour, time.Minute, now, SourcePassive)})
	p.Report(&Key{ID: "A"}, OutcomeRateLimited, now, 0)
	if len(sink.events) == 0 {
		t.Fatal("证据冷却(>5min)必须走持久化出口")
	}
	// 新池按行恢复:同一 rate 桶冷却保留
	p2 := threeKeys()
	rows := make([]CooldownRecord, 0, len(sink.events))
	for _, c := range sink.events {
		rows = append(rows, CooldownRecord{KeyID: c.keyID, Bucket: c.bucket, Until: c.until, Consec: c.consec, Seq: c.seq})
	}
	p2.LoadCooldowns(rows, now)
	if remain := p2.CooldownRemain("A", now); remain < 119*time.Minute {
		t.Fatalf("重启后证据冷却应恢复: %v", remain)
	}
}

type capturedEvent struct {
	keyID, bucket string
	until         time.Time
	consec        int
	seq           int64
}

type captureSink struct {
	events []capturedEvent
}

func (s *captureSink) SaveCooldown(provider, keyID, bucket string, until time.Time, consec int, seq int64) error {
	s.events = append(s.events, capturedEvent{keyID: keyID, bucket: bucket, until: until, consec: consec, seq: seq})
	return nil
}

func TestRecordWindows_未知ID与清档(t *testing.T) {
	now := base
	p := threeKeys()
	p.RecordWindows("ghost", []WindowObs{strategyWindow("5h", 50, time.Hour, time.Minute, now, SourceActive)})
	if _, ok := p.windows["ghost"]; ok {
		t.Fatal("未知成员不得入档")
	}
	p.RecordWindows("A", []WindowObs{strategyWindow("5h", 50, time.Hour, time.Minute, now, SourceActive)})
	if len(p.windows["A"]) != 1 {
		t.Fatalf("已知成员应入档: %+v", p.windows["A"])
	}
	// 一次响应只含 5h 时,weekly 继续保留旧观测时刻,之后按新鲜期自然陈旧。
	weekly := strategyWindow("weekly", 70, 3*24*time.Hour, 3*time.Hour, now, SourceActive)
	p.RecordWindows("A", []WindowObs{weekly})
	p.RecordWindows("A", []WindowObs{strategyWindow("5h", 40, 2*time.Hour, time.Second, now, SourceActive)})
	if len(p.windows["A"]) != 2 || p.windows["A"][1].Kind != "weekly" ||
		!p.windows["A"][1].ObservedAt.Equal(weekly.ObservedAt) {
		t.Fatalf("部分窗口更新应保留未返回窗口及旧观测时刻: %+v", p.windows["A"])
	}
	p.RecordWindows("A", nil)
	if _, ok := p.windows["A"]; ok {
		t.Fatal("空观测应清档")
	}
	// 观测零状态迁移:入档前后成员状态不变
	if st := p.StateOf("A", now); st != "healthy" {
		t.Fatalf("观测不得触碰状态机: %s", st)
	}
}
