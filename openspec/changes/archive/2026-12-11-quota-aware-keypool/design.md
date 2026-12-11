# Design

## Context

调度面已就绪:keypool 三桶冷却/欠费分桶/EMA(ADR-0025)、会话亲和(ADR-0020)、OAuth 订阅 lane(ADR-0021,anthropic 首切片)、余额观测与回写闭环(keypool-credit-bucket)。缺口在「额度作为第一调度资源」:订阅套餐的 5h/周窗口状态池内不可见,订阅 429 只能指数退避猜时刻;多账号运营无可选策略。取证矩阵见 proposal Why;现有 `provider_balances`/`balance` 评估循环/`CooldownSink` 持久化是三块可复用的同构先例。

## Goals / Non-Goals

**Goals:** 额度档案进池(Pick 可消费);策略声明制且缺省逐字节等价;订阅 429 冷却按证据而非猜测;归因列让逐 key 用量与逐 key 余额衰减精确;观测面(admin API)可用。

**Non-Goals:** 控制台页面(后续小 change,本 change 只交付 admin API + 契约);Codex/Gemini OAuth lane 及其额度查询(机制备好,lane 立项时接入);基于消耗速率估计的精确到期前用完(soonest_reset 已覆盖朴素重置序)/速度/最便宜策略;无编程入口厂商的抓取器;集群共享额度状态(随 ADR-0006 演进);账号级并发闸(ADR-0021 已登记)。

## Decisions

1. **新包 `internal/quota`,与 `balance` 同构**:Querier 接口 + 逐 key Bearer 构造语义(key 参数传入)/账户级单查哨兵;包不 import keypool/protocol,观测结果经装配层回调进池(`RecordCreditExhausted` 同构)。被动头捕获不进 quota 包:anthropic oauth 出站响应在 proxy 读 `unified-*` 头,经装配注入的观察者接口入池——捕获点是协议路径,解析与入池是池边界,两边不互相 import。备选(把捕获塞进 adapter)否决:adapter 契约面(Prepare/转发字节)会为观测开口子。
2. **窗口档案统一形态**:每成员 `windows[] {quota_kind, kind(5h/weekly/monthly/自定义), remaining_percent(0-100), reset_at, observed_at, source(passive|active)}`;各厂商解析层负责归一(GLM `nextResetTime` 毫秒、Claude 头 epoch 秒利用率取 100−、OpenCode `resetsAt` RFC3339 → 统一 RFC3339 UTC)。percent 与 reset 至少其一可解析才算有效观测,部分字段缺失允许(kind 单行存可得维度)。持久化行带 quota kind 隔离源切换;一次响应仅 upsert 实际返回窗口,未返回窗口保留原观测时刻并自然陈旧;池内按 kind 合并部分窗口。**窗口取数口径**:策略与证据冷却只消费模型推理共享窗口(按「窗口剩余百分比最小」取最紧窗口);GLM `mcp-monthly` 是 MCP 工具额度,只在管理面展示,不得参与模型选号或 429 冷却证据;按请求模型分摊的窗口(火山 AFP 模型系数扣减等)仅展示、不参与通用择号——池按渠道共享,择号判据与请求模型耦合会破坏 Pick 无模型上下文的现状语义(Anthropic 的 `seven_day_opus`/`seven_day_sonnet` 分模型窗口同理按展示处理)。
3. **策略=Pick 内排序函数,表驱动**:`weighted`(现状 smooth WRR)/`sequential`(声明序取首可用)/`least_used`(归因已结算消耗升序,权重决胜)/`remaining`(余量降序,余额代理,权重兜底)/`soonest_reset`(最早未来重置时刻升序,已过重置/陈旧档案视同无排序键回落权重——朴素「到期前用完」,零新增观测面,复用证据冷却已消费的 reset_at)。策略在构造池时随 `KeyInput` 注入,Compare 语义替换 `best` 判定,O(n) 与锁内选择维持;冷却过滤/EMA 让位(remaining 的 EMA 叠加沿用有效权重思路,不让位语义新增分支)在所有策略下先于排序执行。备选(独立 Scheduler 接口族)否决:各策略共享同一可用性过滤与 Report 路径,抽象只隔一个比较器,接口族是过度结构。
4. **归因列与衰减根修**:迁移 0027 加 `usage_logs.upstream_key_id TEXT NULL` + `(provider, upstream_key_id, created_at)` 索引;metering 写入从 attempt 上下文取池成员 ID(落账覆盖任何出口——失败/断连行同样归因,逐成员错误可见性顺带补齐);新增按成员消耗聚合供 least_used 与逐 key 余额衰减使用——现有 `SpendSince` 按渠道全域消耗衰减每把 key 的近似在多 key 渠道双计,改归因口径是根修而非新分支;估算行(`estimated=1`)不计入调度归因,与已结算口径一致。
5. **订阅 429 证据冷却**:Report 路径内判定——渠道声明 claude-oauth ∧ 无 Retry-After ∧ 档案存在且未陈旧 → rate 桶 until=档案窗口中最早到期且晚于当前的重置时刻(可超 30min 阶梯上限,持久化沿用 ≥5min 规则);否则既有阶梯。错误分类在判定表已走完,本决策只改池的跨请求记忆,与欠费桶先例同构。
6. **quota 源声明与配对校验**:`providers[].quota.kind` 值域见 spec;校验函数进 `config` 包 auth 校验同文件域(单源,渲染值域文案),控制面拓扑守门复用(`AuthDeclarationViolations` 先例);`control.Provider` 增 `Quota`/`KeyStrategy` 字段,快照缺席回落缺省(managed 并发准入回落先例)。
7. **评估循环**:quota Service 与 balance Service 同族(启动即评一轮→间隔评估→单渠道手动 refresh 合流;缺省间隔 1h、单查超时 10s,沿用 balance 缺省);查询按 key 独立超时;失败留痕与成员连续失败计数,不冷却。被动捕获由 proxy 同步解析并立即入池,档案经有界异步队列落库(队列满仅告警、不回压推理请求),全程零额外请求/零响应字节改动。MiMo `v1/platform/balance`(现金/赠金/信控余额)不并入本能力——余额观测归 provider-balance-alerting 值域,其 API-key 形态落地为该值域新 kind 时零涉窗口档案。volc-ark 消费官方 `GetAFPUsage`(四窗口 Quota/Used/ResetTime),`GetUsageDetails`(按模型分摊明细)仅总览展示可选,不进择号口径。
8. **volc-ark 账户级**:查询落 `__account__` 哨兵行(`AccountKeyID` 先例),不回写池、不进排序,仅总览与既有告警链;签名复用 volc-bss 签名机制。
9. **fixture 与诚实边界**:各家端点形态以 conformance fixture(golden)钉住;真机字段实证挂凭据外部条件(ADR-0021 纪律),解析失败静默零副作用(不冷却不禁用),档案陈旧视同无数据——漂移的最坏后果是「回到升级前行为」,不是错误调度。2026-12-11 深度取证后的证据水位:GLM 由用户 Coding Plan 真机响应确认 `data.limits[].type/unit/percentage/nextResetTime`;CC Switch `coding_plan.rs` 交叉印证 `TOKENS_LIMIT unit=3` 为 5h、`unit=6` 为 weekly,`TIME_LIMIT` 为 MCP 月窗,`nextResetTime` 为毫秒;脱敏真机 fixture 已纳入。官方 GLM usage 插件仍只映射 5h 与 MCP 月窗,未知显式 unit 不猜测。MiniMax Token Plan(`/v1/token_plan/remains` 为当前主路径,Magpie 与 MiniMax Code 客户端直接使用;数值 `*_remaining_percent` 为剩余口径。官方 M Plan 文档仍列 `/backend/account/token_plan/remains_percent`,但客户端记录其对账号返回空 shape,故只作兼容回退;该路径的带 `%` `*_used_percent` 形态反算剩余度。新路径 schema 未完整官方化,本仓仍缺真机 fixture、OpenCode Go(官方文档,`usage.{rolling,weekly,monthly}.{status,percent,resetsAt}`,percent 为已用口径归一时取 100−,Teams 成员键/service-account 键口径已文档化;Magpie/CC Switch 均指出 percent=0 的 resetsAt 是空窗占位,不作为重置证据)、火山 `GetAFPUsage`(官方文档,四窗口 Quota/Used 为字符串、ResetTime/SubscribeTime 为毫秒 epoch,个人版;企业版 GetSeatAFPUsage 不进首切片)均为官方文档级;Claude `unified-*` 头为逆向多源交叉(claude-pulse + Magpie 从 Claude Code rate-limit event 合成同名头,可佐证字段值形态但非上游原始 header 证明;本仓 OAuth 真机捕获仍待验证),按观察形态实现并登记未文档化事实;MiMo 为官方 credits-get 文档+社区模板级(`quota.{remaining,total,used}_credits`,周期结束 `period.end_at` 为 UTC `YYYY-MM-DD HH:mm:ss`,按 `plan` 档案保存重置时刻)。CLIProxyAPI 所查 revision `8aaf875` 未发现这些 API-key 套餐查询器,其 quota 功能讨论不作为字段证据。
10. **ADR-0029**:按 backlog 升格规则补 `docs/adr/0029-quota-aware-keypool.md`,记录「额度档案统一形态/策略缺省零变化/证据冷却/逐家证据门控」四条裁决与备选否决。

## Risks / Trade-offs

- [GLM monitor 端点非契约化 API(官方插件源码实证),可能漂移] → fixture 钉形态 + 解析失败零副作用 + 陈旧回落;漂移最坏=功能退化为加权调度
- [额度源切换时相同 provider/member/window ID 的旧档案串源] → member_quotas 存 quota_kind,池构建/重启按当前 kind 过滤并对账清理旧 kind;异步迟到响应带来源指纹,拓扑/凭据变更后丢弃
- [被动档案有界队列满时该次事实不持久化] → 不回压推理请求;告警留痕,同账号下一次成功响应会再次捕获,新鲜期到期后自动回落无档案
- [soonest_reset 把最接近重置的成员打最狠,429 频次升高] → 声明制自选 + 订阅 429 证据冷却接住;按运营意图自担(与余额代理失真同纪律)
- [额外查询调用增加账号风控面] → 频率缺省 1h、UA 与推理一致、声明制可关;Claude 被动捕获零额外请求;登记保号风险运营者自担(与 ADR-0021 同立场)
- [remaining 的余额代理归一在币种混杂渠道失真] → 币种不一致视同无数据回落权重(与 cliff 判定同纪律)
- [least_used 以 credit 消耗为序,不同模型成本差异使「用量」语义偏财务] → 声明为「已结算消耗最少」,文档明示;token 维度留后续按需加
- [证据冷却超 30min 上限与重启恢复交互] → 沿 ≥5min 落库规则恢复,spec 场景钉住;不新造持久化通道
- [归因列回填历史行不可行(NULL)] → 聚合只计非空行,least_used 不因旧行偏置;衰减在下次快照刷新后自然精确

## Migration Plan

纯增量:迁移 0026 建 `member_quotas`(含 quota_kind 来源隔离列)、0027 加 `usage_logs.upstream_key_id`;既有配置零变化(不声明 `quota:`/`key_strategy` 即现状)。回滚=移除声明,两表可 drop(档案可再生、归因列 NULL 无损),无数据迁移风险。

## Open Questions

- GLM `limits[]` 中周窗口的分类字段已由真机响应与 CC Switch 源码确认: `TOKENS_LIMIT unit=6` 为 weekly;`nextResetTime` 是毫秒。Magpie 将 `TIME_LIMIT` 的 MCP 用量与模型额度分开,本仓 MCP 窗口仅展示。团队版 `bigmodel-organization` 头形态不进首切片(官方用量插件明示仅支持个人版)
- MiniMax/MiMo/OpenCode Go/火山及 Claude OAuth 真机样本与 smoke 仍需对应凭据;不阻塞实现,仅补 conformance 验收记录
- 火山 `GetUsageDetails` 明细是否进总览二期展示——不影响本 change 契约,归档后按需追加;企业版席位口径(GetSeatAFPUsage)不进首切片
