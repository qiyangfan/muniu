# keypool-scheduling Specification

## Purpose

keypool 多 key 调度的欠费分桶与持久化纪律:上游欠费证据(封闭白名单)独立于限流桶按阶梯冷却,冷却状态跨重启/热替换无损;余额观测逐 key 回写联动调度(欠费让位、充值提前释放),观测与调度闭环。失败分桶、按因休息、休息可被证据提前赦免,是「知道没钱」到「不再往那儿发」的完整链路。

## Requirements

### Requirement: 欠费桶与限流桶分离

上游欠费证据必须 (MUST) 使 key 进入**欠费冷却**而非通用 429 冷却:阶梯 30 分钟起步、连续欠费 ×2 推进、2 小时封顶;任何一次成功必须 (MUST) 清零阶梯;欠费冷却期间 Pick 必须 (MUST) 不选中该 key。failover 错误分类与判定表必须 (MUST) 零改动(欠费对换道语义仍归限流类,首 token 前照常换道)。

#### Scenario: 402 进欠费桶

- **WHEN** 某上游调用返回 HTTP 402
- **THEN** 该 key 记欠费冷却 30 分钟(非 429 桶的 Retry-After 语义),后续 Pick 不选中

#### Scenario: 阶梯推进与封顶

- **WHEN** 同一 key 连续第三次欠费
- **THEN** 欠费冷却时长为 2 小时(30m→1h→2h 封顶),不再增长

#### Scenario: 成功清零阶梯

- **WHEN** 冷却到期后该 key 的一次调用成功
- **THEN** 欠费阶梯清零,后续欠费重新从 30 分钟起步

#### Scenario: insufficient_quota 进欠费桶

- **WHEN** OpenAI 兼容上游返回错误体错误码 `insufficient_quota`
- **THEN** 该 key 进欠费桶;同状态码的非白名单形态仍走既有桶

### Requirement: 欠费证据白名单封闭

欠费证据识别必须 (MUST) 限于封闭清单(HTTP 402;错误体错误码 `insufficient_quota`),必须 (MUST) 不按错误文案做模糊匹配;白名单外的一切失败必须 (MUST) 维持既有桶与分类。

#### Scenario: 文案不触发欠费桶

- **WHEN** 上游 400 错误文案含「余额不足」字样但状态码非 402 且错误码不在白名单
- **THEN** 按既有 bad_request 语义处理,不进欠费桶

#### Scenario: 白名单外 429 维持限流桶

- **WHEN** 上游 429 无欠费错误码且带 Retry-After
- **THEN** 走既有 429 桶(Retry-After 语义),不进欠费桶

### Requirement: 冷却持久化与热替换无损

冷却时长 ≥5 分钟的状态(欠费桶与 429 桶长冷却)必须 (MUST) 落库(渠道/键/桶类型/至时刻/连续步)并在启动时加载恢复;<5 分钟瞬态冷却必须 (MUST) 不落库;SIGHUP 拓扑热替换必须 (MUST) 保留运行态冷却(键仍在配置则状态无损,键已移除则对应持久行清除);重启后对已冷却 key 必须 (MUST NOT) 立即重试。

#### Scenario: 重启恢复长冷却

- **WHEN** 某 key 欠费冷却至 T+2h,网关在 T+30min 重启
- **THEN** 启动加载后该 key 在 T+2h 前不被 Pick 选中

#### Scenario: 瞬态冷却不落库

- **WHEN** 某 key 因 5xx 连续失败冷却 30 秒
- **THEN** 不产生落库写入

#### Scenario: SIGHUP 保留运行态

- **WHEN** 某 key 欠费冷却中执行 SIGHUP 拓扑热替换且该 key 仍在配置
- **THEN** 冷却至时刻与阶梯无损;该 key 已从配置移除则其持久行被清除

### Requirement: 余额回写联动调度

逐 key 余额源(deepseek/moonshot/openrouter/billing-compat)的有效余额=0 必须 (MUST) 触发该 key 记欠费冷却(阶梯与上游欠费桶共用);后续评估该 key 余额>0 必须 (MUST) 提前解除欠费冷却并清零阶梯;账户级源(aliyun-bss/volc-bss/manual)必须 (MUST) 不回写池;回写必须 (MUST) 幂等——重复评估不推进阶梯、不刷新至时刻。

#### Scenario: 余额归零回写

- **WHEN** deepseek 余额源评估某 key 有效余额=0
- **THEN** 该 key 记欠费冷却 30 分钟,metrics cause=balance

#### Scenario: 充值提前释放

- **WHEN** 该 key 欠费冷却中且下一轮评估余额>0
- **THEN** 立即解除冷却并清零阶梯,下一轮 Pick 可选中

#### Scenario: 账户级源不回写

- **WHEN** aliyun-bss 源评估账户余额=0
- **THEN** 仅触发既有告警链,池状态零变化

#### Scenario: 回写幂等

- **WHEN** 同一 key 连续两轮评估有效余额均=0
- **THEN** 冷却至时刻与阶梯不因重复评估而推进

### Requirement: 账号凭据来源

keys 的账号引用成员(`account:`)必须 (MUST) 在池快照解析时从账号存储取回凭据并按普通 key 成员入池;解析失败(账号不存在/已删除/凭据空)按该 key 不可用收缩,不得 (MUST NOT) 使请求携带空凭据出站,也不得 (MUST NOT) 因账号凭据引入任何调度特例分支——WRR/冷却/三态/欠费分桶/熔断让位对账号凭据与静态 key 逐字节同一语义。凭据刷新成功后,池内后续请求必须 (MUST) 取到新 token(零重启、零拓扑操作)。

#### Scenario: 解析失败收缩

- **WHEN** keys 含 `account: acc_x` 且账号存储中无此账号(运行中被删)
- **THEN** 该渠道池收缩该成员(其余 key 正常调度),留痕可观测

#### Scenario: 启动装配时引用不存在账号失败

- **WHEN** 配置文件源声明 `account: acc_x` 而账号存储无此账号,进程启动装配
- **THEN** 装配失败(fail-fast);控制面拓扑同场景下快照替换被拒绝、旧快照保留

#### Scenario: 调度形态等价

- **WHEN** 全账号渠道与全静态 key 渠道各按同权重同状态运行
- **THEN** 两侧 Pick/Report 行为逐字节一致,账号成员无任何调度特例

#### Scenario: 刷新后凭据生效

- **WHEN** 账号 token 刷新成功且池已在调度中
- **THEN** 下一请求出站即携带新 token,无需重启或热替换

### Requirement: 冷却桶独立计时

key 必须 (MUST) 为限频(429)、欠费、5xx 瞬态维护互不覆盖的独立冷却截止;任一桶未到期即不可选;新事件只更新所属桶,不得 (MUST NOT) 改写其他桶的至时刻或阶梯;成功只清零连续计数与已到期桶,不得 (MUST NOT) 取消仍在计时的其他桶。

#### Scenario: 在途 429 不覆盖欠费桶

- **WHEN** key 处于欠费冷却,一笔在途请求随后收到 429
- **THEN** rate 桶按 429 语义计时,credit 桶保持原至时刻与阶梯;充值后 credit 可正常提前释放

#### Scenario: 两桶并存

- **WHEN** 同一 key 同时存在未到期的 rate 与 credit 冷却
- **THEN** Pick 不选中;两个桶各自到期,不因一个桶到期而提前放行

#### Scenario: 成功不清其他桶

- **WHEN** key 的一次真实请求成功,同时仍有未到期的限频冷却
- **THEN** 成功清零连续计数,但不取消限频冷却

### Requirement: 桶级持久化与释放

长冷却必须 (MUST) 按 `(provider, key, bucket)` 多行持久化并各自恢复;credit 桶全程落库,rate 桶 ≥5 分钟落库,5xx 瞬态不落库;余额充值回写只允许 (MUST) 清除 credit 桶,rate 桶不受影响;清除事件必须 (MUST) 只删对应桶行;成功与启动加载必须 (MUST) 清除已到期行,不得 (MUST NOT) 提前删除未到期行。

#### Scenario: 充值只释放欠费

- **WHEN** key 同时有 credit 与 rate 冷却,余额回写为正值
- **THEN** 只清除 credit 行并清零欠费阶梯;rate 冷却继续生效

#### Scenario: 重启恢复双桶

- **WHEN** key 的 credit 与 rate 长冷却均已落库,网关重启
- **THEN** 两个桶的至时刻与阶梯分别恢复,任一到期末到前 key 不可选

#### Scenario: 瞬态不落库

- **WHEN** key 因 5xx 连续失败进入 30 秒瞬态冷却
- **THEN** 不产生持久化行

#### Scenario: 过期行清理

- **WHEN** 库内冷却行已过期,进程重启或该 key 随后成功
- **THEN** 过期行被删除,未到期桶行保持不变

### Requirement: 请求级错误不进入 key 健康度

key 健康度与冷却必须 (MUST) 只消费 key 级信号:429/401/403/欠费更新冷却、禁用与 EMA;5xx 保留连续计数冷却;400/404/未知 4xx/客户端断连/预算中断不得 (MUST NOT) 改变 EMA、冷却或禁用。分类以 `error-evidence-scope` 判定表为唯一源。

#### Scenario: 参数错误不动 key

- **WHEN** 上游返回 400 参数错误或 404 候选模型不存在
- **THEN** 该 key 的 EMA、连续计数、冷却与禁用状态均不变

#### Scenario: 限频仍冷却 key

- **WHEN** 上游返回 429
- **THEN** 该 key 按既有 Retry-After/阶梯语义进入冷却,EMA 记录失败

#### Scenario: 客户端断连不记失败

- **WHEN** 客户端在响应完成前断连
- **THEN** 该 key 不记录 EMA 失败,不进入冷却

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
