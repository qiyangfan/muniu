# Spec Delta

## ADDED Requirements

### Requirement: 调度策略声明与缺省等价

`providers[].key_strategy` 值域必须 (MUST) 为 `weighted`(缺省)|`sequential`|`least_used`|`remaining`|`soonest_reset`,非法取值加载期拒绝,报错文案与值域清单同源渲染;YAML 加载与控制面拓扑守门必须 (MUST) 消费同一套共享校验函数;控制面快照字段缺席必须 (MUST) 回落缺省 `weighted`。未声明或声明 `weighted` 的池,选择行为必须 (MUST) 与现状 smooth WRR 逐字节等价。策略只允许 (MUST) 改变 Pick 在可用成员间的选择次序,必须 (MUST NOT) 改变冷却桶、欠费分桶、EMA、禁用、failover 判定与换道预算的任何语义。

#### Scenario: 缺省逐字节等价

- **WHEN** 渠道未声明 key_strategy(或控制面快照无此字段),同权重同状态运行
- **THEN** Pick 序列与升级前 smooth WRR 输出一致(回归测试逐字节比对)

#### Scenario: 非法值拒绝

- **WHEN** 配置声明 `key_strategy: fastest`
- **THEN** 加载失败(控制面拓扑同载荷同判),报错文案列出全部合法值

#### Scenario: 策略不触碰状态机

- **WHEN** 任意策略下同一成员发生 429/5xx/402/401
- **THEN** 冷却、欠费分桶、EMA 与禁用状态迁移与 weighted 模式完全一致

### Requirement: sequential 策略语义

`sequential` 必须 (MUST) 按配置声明顺序取首个可用成员:队首成员冷却/禁用/欠费中则顺延其后成员;队首恢复可用后回到队首(严格顺序,不做轮转、不消费权重)。

#### Scenario: 队首可用恒选中

- **WHEN** 渠道声明 sequential 且三把 key 均可用
- **THEN** 连续 Pick 全部落到声明顺序第一把

#### Scenario: 队首冷却顺延与恢复回队首

- **WHEN** 队首进入限频冷却后冷却到期
- **THEN** 冷却期间 Pick 顺延第二把,到期后恢复选中队首

### Requirement: least_used 策略语义与用量归因

计量落账行必须 (MUST) 携带 `upstream_key_id`(该次消耗归属的上游池成员 ID),列可空(迁移前旧行),归因聚合必须 (MUST) 只计非空行。`least_used` 必须 (MUST) 选归因已结算消耗最少的可用成员,并列或无归因数据时按配置权重决胜;归因缺失必须 (MUST NOT) 被视为已消耗。

#### Scenario: 落账行携带归因

- **WHEN** 一次经池成员 K 的请求完成落账
- **THEN** 该 usage 行 upstream_key_id=K,按 provider+成员可聚合出消耗

#### Scenario: 最少消耗者优先

- **WHEN** 渠道声明 least_used 且成员 A 归因消耗低于 B
- **THEN** Pick 优先选中 A,直至消耗反超后自然轮替

#### Scenario: 旧行不参与归因

- **WHEN** 迁移前的历史行 upstream_key_id 为 NULL
- **THEN** 归因聚合忽略该行,least_used 不因旧行偏置任何成员

### Requirement: remaining 策略语义

`remaining` 必须 (MUST) 以成员共享窗口中最紧窗口(剩余百分比最小)为剩余度降序选择可用成员:有窗口额度档案的成员取其窗口剩余百分比最小值;无档案但有逐 key 有效余额的成员以 余额÷渠道内最大观测余额 为代理剩余度;两者皆无或档案陈旧的成员按配置权重排序兜底。低剩余度成员必须 (MUST) 仅在无更高剩余度可用成员时被选中(自然让位),必须 (MUST NOT) 因低剩余度进入冷却、禁用或任何状态迁移。仅约束模型推理请求的共享窗口参与择号;GLM `mcp-monthly` 窗口必须 (MUST) 保留在额度总览,但必须 (MUST NOT) 参与模型排序或 429 重置证据。按请求模型分摊的窗口(如火山 AFP 模型系数)不得 (MUST NOT) 参与通用排序——池按渠道共享,择号判据不得与请求模型耦合。

#### Scenario: 剩余度降序

- **WHEN** 渠道声明 remaining,成员 A 档案窗口剩余 80%、B 为 30%,均可用
- **THEN** Pick 优先选中 A,B 仅在 A 不可用时被选中

#### Scenario: 多窗口取最紧

- **WHEN** 成员 A 窗口剩余 5h 90%、weekly 40%;成员 B 5h 30%、weekly 90%
- **THEN** A 剩余度 40%(weekly)、B 为 30%(5h),A 优先

#### Scenario: 余额代理剩余度

- **WHEN** 成员无额度档案但有逐 key 有效余额(10 与 100,同渠道)
- **THEN** 代理剩余度 0.1 与 1.0,高余额者优先

#### Scenario: 无数据回落权重

- **WHEN** 渠道内成员均无档案与余额观测
- **THEN** 排序回落配置权重,行为与 weighted 一致

#### Scenario: 模型分摊窗口不参与择号

- **WHEN** 渠道额度按模型系数分摊,不同请求模型指向不同分摊窗口
- **THEN** 择号仍只按共享窗口剩余度排序,不因请求模型变化切换判据

#### Scenario: GLM MCP 额度不参与模型择号

- **WHEN** GLM 成员同时有 `5h`/`weekly` 窗口与 `mcp-monthly` 窗口
- **THEN** `mcp-monthly` 保留在额度总览,但不影响模型成员排序或订阅 429 重置证据

### Requirement: soonest_reset 策略语义

`soonest_reset` 必须 (MUST) 以成员共享窗口中最早的未来重置时刻升序选择可用成员:排序键只取晚于当前时刻且未陈旧的重置时刻;重置时刻已过(窗口已滚动但未再观测)或档案陈旧的成员视同无排序键,与无档案成员一并按配置权重兜底。被排序选中的成员必须 (MUST NOT) 因排序结果进入冷却、禁用或任何状态迁移。

#### Scenario: 最早未来重置优先

- **WHEN** 渠道声明 soonest_reset,成员 A 窗口 30 分钟后重置、B 为 3 小时后,均可用
- **THEN** Pick 优先选中 A,B 仅在 A 不可用时被选中

#### Scenario: 已过重置时刻不作排序键

- **WHEN** 成员档案重置时刻早于当前时刻且此后无新观测
- **THEN** 该成员视同无排序键按配置权重兜底,不得因过期重置时刻被持续选中

#### Scenario: 无档案回落权重

- **WHEN** 渠道内成员均无窗口档案
- **THEN** 排序回落配置权重,行为与 weighted 一致

### Requirement: 订阅 429 冷却证据升级

渠道声明 `quota: claude-oauth` 且池内持有该成员窗口重置证据时,不带 `Retry-After` 的 429 必须 (MUST) 将限频桶冷却至证据窗口中最早到期且晚于当前时刻的重置时刻(允许超出既有 30 分钟阶梯上限);无证据或证据陈旧必须 (MUST) 回落既有指数阶梯;带 `Retry-After` 的 429 仍以 Retry-After 优先。错误分类、换道判定与 failover 预算必须 (MUST) 零变化。

#### Scenario: 证据冷却至窗口重置

- **WHEN** oauth 渠道成员此前成功响应捕获 5h 窗口重置时刻 T,现收到无 Retry-After 的 429
- **THEN** 限频桶冷却至 T,期间 Pick 不选中该成员,重启后经持久化恢复

#### Scenario: 无证据回落阶梯

- **WHEN** 同渠道成员无任何窗口档案(如进程刚启动)即收到 429
- **THEN** 按既有 60s 指数阶梯冷却,行为与升级前一致

#### Scenario: 判定表零变化

- **WHEN** 订阅 429 发生,无论是否采用证据冷却
- **THEN** 错误分类仍归限流类、换道照常、候选预算照常计次
