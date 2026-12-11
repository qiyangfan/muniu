# Proposal: quota-aware-keypool(套餐额度观测 + 号池调度策略)

## Why

号池现状只有「故障后换」的反应式语义(429/5xx/欠费冷却),缺订阅套餐时代的「事前调度」:包月套餐按 5h/周/月窗口计量,额度是第一调度资源——窗口内用完即停、到点重置,指数退避猜冷却时刻既浪费又误判;多账号运营还需要按序用完、余量优先、用量均衡等可选策略。ADR-0021 已确认订阅转 API 是对标竞品后的唯一真缺口,额度观测与调度是其运营闭环的下一块。

2026-12-11 全景取证(覆盖 codingplan.fyi 数据库 43 平台/150 套餐 + cc-switch 用量查询预设生态)并同日深度取证升级(官方插件源码/官方 API 文档逐家钉形态),按可编程入口分四类:

- **逐 key 凭据可查(本 change 接入)**:智谱 GLM Coding Plan(`{host}/api/monitor/usage/quota/limit`,官方插件源码实证:裸 Authorization 值、CN/国际域同路径)、MiniMax Token Plan(`/v1/token_plan/remains` 为主路径,Magpie 与 MiniMax Code 客户端直连;官方 M Plan 文档的 `/backend/account/token_plan/remains_percent` 保留兼容回退,覆盖剩余数字与已用百分比字符串两种响应)、小米 MiMo Token Plan(`v1/platform/token_plan`,官方公告+社区模板:credits 余量)、OpenCode Go(`inference/go/v1/usage`,官方文档:rolling/weekly/monthly 三窗口 percent+resetsAt,Teams 成员键口径已文档化)。MiMo 钱包余额端点(`v1/platform/balance`)归既有余额观测域,不进本 change。
- **OAuth 订阅 lane 可查**:Claude Pro/Max(`anthropic-ratelimit-unified-*` 响应头 5h/7d 利用率+重置,订阅 429 不带 Retry-After);Codex(`wham/usage` + `x-codex-*` 头,挂 Codex OAuth lane 切片,机制本 change 备好)。
- **账户级签名可查**:火山方舟 AgentPlan(`GetAFPUsage`,官方文档:5h/日/周/月四滚动窗口 Quota/Used/ResetTime,Access-Key 签名;`GetUsageDetails` 是按模型用量明细,非余量端点,仅可选总览展示)。
- **无可编程入口(明确不做)**:Kimi 会员/Step Plan/阿里 Coding·Token Plan/百度千帆/腾讯云 TokenHub/讯飞 Astron 等仅控制台或 CLI 可查;Cursor/Copilot/Qoder/TRAE 等 IDE 订阅无 API-key 上游形态,不构成网关渠道问题域。

## What Changes

- 新增**上游成员额度档案**:每池成员的窗口额度观测(剩余百分比+重置时刻+观测时刻+来源+额度源 kind),池策略与证据冷却只消费全账号共享窗口,模型分摊窗口(如火山 AFP 按模型系数扣减)仅展示不参与通用择号——池按渠道共享,按模型分窗口择号会引入请求模型耦合,超出本 change 范围。两种观测机制:被动捕获(Claude OAuth `unified-*` 头,随推理响应零额外请求,档案经有界异步队列落库)+ 主动查询(`quota:` 源声明,glm-plan / minimax-plan / mimo-plan / opencode-go 逐 key Bearer 查询;volc-ark 账户级签名查询);SQLite 持久化,重启后窗口状态不丢。部分窗口响应只更新返回窗口,未返回窗口保留原观测时刻并自然陈旧;来源切换不复用旧 kind 档案。
- 新增**号池调度策略** `providers[].key_strategy`:`weighted`(缺省,现状 smooth WRR 逐字节不变)| `sequential`(按序用完,冷却/欠费让位,恢复回队首)| `least_used`(归因用量最少优先)| `remaining`(余量优先:额度百分比/余额余量大者优先,低余量自然让位)| `soonest_reset`(最快重置优先:最早未来重置窗口先用,重置已过/档案陈旧视同无据)。策略只改 Pick 排序,failover 判定表、冷却桶、EMA、禁用语义零改动。
- 新增 **usage_logs.upstream_key_id 归因列**(迁移):每次落账行归属实际使用的上游池成员;`least_used` 与逐 key 余额衰减共同消费;顺带修复现有逐 key 有效余额按渠道全域消耗近似导致的多 key 失真。
- **订阅 429 冷却证据升级**:池内持有该成员窗口重置证据时,订阅类 429 冷却至证据重置时刻(替代指数阶梯猜测);无证据回落现状阶梯。错误分类与换道判定零改动。
- 管理面只读**额度总览端点**(渠道→成员→窗口)与 OpenAPI 契约同步;控制台页面登记为后续小 change。
- **明确不做**(证据门控,见 Non-goals):Kimi 会员/Step Plan/阿里 Coding·Token Plan/百度千帆/腾讯云 TokenHub/讯飞 Astron 等无编程入口的抓取器;Cursor/Copilot 等非 API 渠道形态;最便宜优先、速度优先、基于消耗速率估计的精确到期前用完(朴素重置序由 soonest_reset 覆盖)策略;Codex 额度监控(随 Codex OAuth lane 切片,本 change 的机制与查询器形态已为其备好);Gemini OAuth 额度(随 gemini lane 切片,端点未取证)。

## Capabilities

### New Capabilities

- `upstream-quota-observation`:上游套餐/账号额度观测——`quota:` 源声明值域与逐家证据门控、被动头捕获、主动查询器(GLM/MiniMax 逐 key;火山账户级)、窗口额度档案持久化与新鲜度、管理面只读可见性。拥有「额度数据从哪来、放哪、怎么看」的全部需求。

### Modified Capabilities

- `keypool-scheduling`:新增调度策略值域与各策略选择语义(缺省 weighted 逐字节等价)、上游成员用量归因、订阅 429 冷却证据升级(重置证据优先于指数阶梯);既有冷却桶/欠费分桶/EMA/禁用语义不变。

## Impact

- 代码:`internal/keypool`(Pick 策略与额度状态)、新 `internal/quota`(观测,与 balance 同构)、`internal/proxy`(策略装配接线、anthropic oauth 出站响应头捕获钩子)、`internal/config`(`quota:`/`key_strategy` 声明与两源共享校验)、`internal/control`(Topology Provider 字段)、`internal/admin` + `contracts/openapi.yaml`(总览端点)、`internal/store`(迁移 0026 `member_quotas`、0027 `usage_logs.upstream_key_id`+索引;续号)、`internal/metering`(归因写入)、`internal/balance`(逐 key 衰减改归因口径)、`cmd/muniu` 装配、`muniu.example.yaml`、`docs/design/*`、`docs/adr/0029`(裁决记录)。
- 依赖:零新增(stdlib `net/http` 手搓,沿 adapter 纪律)。
- 兼容:不声明 `quota:`/`key_strategy` 的部署行为逐字节不变;归因列可空,旧行 NULL 不参与归因聚合;订阅 429 冷却证据仅在已有捕获时生效。
- 控制面:X-01 wire 不动;Topology Provider 增字段属本仓投影,锦官下发缺席时回落缺省 `weighted`(与 managed 并发准入回落先例同构)。
