# ADR-0029:套餐额度档案进池与号池调度策略声明制

- 状态:已接受(2026-12-11;openspec `quota-aware-keypool` 承载)
- 背景:订阅套餐按 5h/周窗口计量,额度是第一调度资源,但池内只有故障后反应式语义(429/5xx/欠费冷却);订阅 429 不带 Retry-After,指数退避猜冷却时刻既浪费又误判;多账号运营缺按序用完、余量优先、用量均衡等可选策略。池按渠道共享、Pick 无请求模型上下文,按模型分摊的窗口(火山 AFP 模型系数、Anthropic 分模型 7d 窗口)不能作为通用择号判据。
- 关联:ADR-0021(OAuth 订阅 lane)、ADR-0025(冷却桶)、ADR-0020(会话亲和)、openspec `keypool-scheduling`、`upstream-quota-observation`、`provider-balance-alerting`

## 决策

1. **窗口档案统一形态**:每池成员 `windows[]{kind, remaining_percent(0-100), reset_at, observed_at, source(passive|active)}`;每行同时存 `quota_kind` 来源隔离,各厂商解析层归一(GLM 毫秒、Claude 头 epoch 秒利用率取 100−、OpenCode percent 为已用口径取 100−、MiniMax Token Plan 按路径兼容数值剩余百分比与旧端点带 `%` 的已用百分比);percent 与 reset 至少其一可解析才算有效观测。相同 quota kind 的部分窗口响应按 kind upsert/合并,未返回窗口保留旧观测时刻;来源切换时旧 kind 对账清除,旧拓扑迟到结果以来源指纹拒写新池。档案持久化在 `member_quotas`(迁移 0026),池启动加载、观测实时入池;被动捕获由有界异步队列持久化,不阻塞推理响应;新鲜期(观测时刻超期)或重置时刻已过的档案视同无数据——漂移最坏后果是「回到升级前行为」,不是错误调度。
2. **策略声明制且缺省零变化**:`providers[].key_strategy` 值域 weighted(缺省)/sequential/least_used/remaining/soonest_reset;策略只替换 Pick 在可用成员间的排序,冷却桶、欠费分桶、EMA、禁用、failover 判定与换道预算零改动;未声明或 weighted 与现状 smooth WRR 逐字节等价(回归测试钉住)。模型分摊窗口与 GLM `TIME_LIMIT` MCP 工具额度只在总览展示、不参与通用择号或 429 重置证据。volc-ark 账户级观测落 `__account__` 哨兵行,不回写池成员。
3. **订阅 429 冷却按证据而非猜测**:渠道声明 claude-oauth 且池内持有该成员未过期窗口重置证据时,无 Retry-After 的 429 冷却至证据窗口中最早到期且晚于当前的重置时刻(可超 30min 阶梯上限,持久化沿用 ≥5min 规则);无证据/证据陈旧回落既有阶梯;带 Retry-After 仍优先。错误分类与换道判定零变化。
4. **逐家证据门控**:quota 源声明值域 none(缺省)/claude-oauth/glm-plan/minimax-plan/mimo-plan/opencode-go/volc-ark,配对校验(claude-oauth 仅 oauth 渠道、bearer 系仅非 oauth 渠道、volc-ark 需 Access-Key)进 config 共享校验单源,YAML 与控制面拓扑两源同判。端点形态以官方文档/官方插件源码为据并经 conformance fixture 钉住;无可编程入口的厂商(Kimi 会员/Step/阿里等)不做抓取器;Codex/Gemini 随 OAuth lane 切片另立。

## 备选与否决

- 独立 Scheduler 接口族承载各策略:五种策略共享同一可用性过滤与 Report 路径,抽象只隔一个比较器,接口族是过度结构——否决,策略=Pick 内排序函数,表驱动。
- 按请求模型分摊窗口参与择号:池按渠道共享,Pick 无模型上下文,判据随请求模型切换破坏现状语义——否决,分摊窗口仅总览展示。
- 额度观测塞进出站 adapter:adapter 契约面(Prepare/转发字节)为观测开口子——否决,被动头捕获在 proxy 出站边界,解析与入池在池边界。
- MiMo 钱包余额(`v1/platform/balance`)并入窗口档案:余额观测归 provider-balance-alerting 值域,混入会让一个 kind 携带两种口径——否决,登记为该值域后续 kind。
- 基于消耗速率估计的「精确到期前用完」、速度/最便宜优先:缺逐账号速率/成本/延迟数据,不能从套餐名或总账猜——否决;朴素重置序由 soonest_reset 覆盖。

## 后果

- 新增迁移 0026(`member_quotas`,含 quota_kind 来源隔离)、0027(`usage_logs.upstream_key_id` + 索引);归因列让逐 key 用量与逐 key 余额衰减精确(现按渠道全域消耗近似在多 key 渠道双计,属根修)。
- 新包 `internal/quota` 与 `balance` 同构(Querier 接口 + 评估循环),被动捕获不入包;GLM 端点非契约化 API,漂移由 fixture + 解析失败零副作用 + 陈旧回落兜底。
- 测试必须覆盖:weighted 逐字节等价、策略零状态机扰动、NULL 归因行不偏置、陈旧/已过重置档案回落、证据冷却重启恢复、判定表全格零改动。
- 回滚:移除声明即现状;两表可 drop(档案可再生、归因列 NULL 无损),无数据迁移风险。
