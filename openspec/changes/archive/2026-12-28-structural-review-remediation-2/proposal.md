# Proposal

## Why

owner 指令全量修复 2026-12-27 全仓结构评审发现的真实问题,不留尾巴。审查结论:上轮收敛普遍「止步于半途」,孪生家族双源/三源复写已成主旋律;含安全闸链双实现(proxy 插件链)、admin 出口纪律碎片化(UNIQUE 字符串比对/审计盲区/吞错)、宪法失真(AGENTS.md store 边界与事实差 8 包)、取数错误信封三轨、价目域沉积入口包等。

## What Changes

- 宪法:AGENTS.md:76 store 边界按事实修订(消费方清单+表归属+不触库包清单)。
- store/admin:唯一冲突哨兵 `isUniqueViolation`(驱动码 1555/2067)消 UNIQUE 字符串比对;oauthCallback 补审计 `auditOAuthCallback`;oauth_accounts 全文件 respondErr 收口;词表常量化五套(Status*/RegState*/ActorKind*/X-01 wire);RuntimeProvider 拆三 ≤4 方法接口;`internal/jwks` 公共包;auth scan/审计 INSERT/占位符/rows.Err 复制收敛;预置 TenantSemanticCacheEnabled/ServiceProjectionCounts。
- proxy:插件链接入公共链(删 rerouteAfterPlugin);chat/lane 孪生 helper 单源(lane 池耗尽补告警=行为对齐);`issueUpstream` 七处前导收敛(native 流补 stopIdle);writer_core 钩子面补全(interrupted/rewriteSuccess);laneCaps 表驱动;`readBodyCapped` 六路统一(截断不再静默回 2xx 半包=缺陷修复);meterStatus/亲和三态枚举化;absorbNon2xx 具名化+回放单点。
- protocol/adapter:`wiremap.go` 双向映射单源三对+回环测试;canonicalBuilder/累积器/streamEncoderBase 骨架(max_tokens>0 防御对齐、gemini thought 丢弃=契约对齐);anthropic 桥接补字符串枚举 tool_choice(史实缺陷);历史 wrapper/别名层拆除;Unsupported 公共接口;EmbeddingsResponse DTO。
- 资金:取数/错误信封单源 obskit(`NewRequestError` 超时归类,quota timeout 语义修正);observe 读放大 3×→1×;semantic put 锁外回读;health Close 幂等;IsTier 删;RingWindow→fixedWindow。
- 装配:价目域下沉 `metering/pricing_build.go`;settlement 物化单点;ratelimit.For 工厂+删 middleware.go 死文件;wasm MiB 进 plugin;内联 SQL/embedder DTO 下沉;quota 声明制零 goroutine;example.yaml 失实行修正。
- web:`useApiQuery`/`useManaged` 单源(Pricing 首屏闪空态修复);managed 双源收敛;errorMessage 单源采纳;Keys 错误双车道;Overview 部分失败保留降级面;dateToLocalInput 单源。
- 开放决策项销案(2026-12-28):①命令 pending 重投互斥——锦官源码取证 at-least-once 实证、ack 409 幂等单写者、action 全幂等;`UpdateControlCommandResult` 加终态守卫+哨兵 `ErrCommandNotPending`。②`sdk::rewrite_json` 提前下沉,json-redactor/pii-masker 迁移为消费方。

## Capabilities

无(纯内部实现收敛+两处行为对齐缺陷修复)。images 插件链序、max_tokens 防御、thought 丢弃、截断判别、lane 告警、quota 超时归类均属缺陷修复/契约对齐,非契约变更。

### New Capabilities

无。

### Modified Capabilities

无。

## Impact

- 代码:约 140 文件 +3000/−2700;新增共享模块 wiremap.go/canonical.go/streambase.go/lane_caps.go/attempt.go/pricing_build.go/jwks/use-api-query.ts;新增测试 ~60 个,突变自检 12+ 轮。
- 行为变化点 9 处(全部为缺陷修复/契约对齐,已在各批报告与 HANDOFF 登记):lane 池耗尽告警对齐、非流式截断不再静默 2xx、max_tokens>0 防御、gemini thought 丢弃、anthropic 桥接 tool_choice 字符串枚举、quota 超时归类 timeout、oauth 错误出口归一+回调审计行、web Pricing/Overview 两处、quota 声明制零 goroutine。
- 验收:`make check` exit 0(vet/lint 0 issues、race 35 包、覆盖率 76.4%、spec-check、plugin-check、web 全链路+e2e+size gate)。
