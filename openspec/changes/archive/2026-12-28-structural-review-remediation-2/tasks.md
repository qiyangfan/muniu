# Tasks

## 1. 止血与宪法

- [x] 1.1 H1 AGENTS.md:76 store 边界宪法修订(消费方清单+表归属+不触库包清单)。
- [x] 1.2 H2 出口纪律簇:store 唯一冲突哨兵 isUniqueViolation(1555/2067);oauthCallback 补审计 auditOAuthCallback;oauth_accounts 全文件 respondErr 收口(6 吞错+1 泄漏)。

## 2. proxy 分片

- [x] 2.1 M1 插件链接入公共链,删 rerouteAfterPlugin(chat 白名单复核回归测试)。
- [x] 2.2 M2 chat/lane 孪生 helper 单源 + lane 池耗尽补告警(行为对齐)。
- [x] 2.3 M3 issueUpstream 七处前导提取 + native 流 stopIdle 补漏。
- [x] 2.4 M4 writer_core 钩子面补全(rewriteSuccess/interrupted)。
- [x] 2.5 P5 流式泵 runStreamPump;P8 absorbNon2xx 具名化+回放单点;P10 assembleSnapshot/newTransport 单点;P11 跳因信封表;P12 validUsageRaw/absorbUsage 单源;P13 泛型 parsedModelHook+applied 去死参;P14 noteStaleIfPending/meterStatus/亲和三态枚举。
- [x] 2.6 M15 laneCaps 表驱动 + readBodyCapped 六路统一(截断缺陷修复)。

## 3. protocol+adapter 分片

- [x] 3.1 M5 wiremap.go 双向映射单源三对 + 回环测试。
- [x] 3.2 M6 canonicalBuilder/累积器/streamEncoderBase 骨架 + max_tokens 防御对齐(契约对齐)。
- [x] 3.3 P6 历史 wrapper/别名层拆除;P7 微重复集(usage/mustJSON/Unsupported 接口/Raw 纪律);P8 包注释。
- [x] 3.4 M16 gemini thought 丢弃守卫(契约对齐);embeddings DTO 预置。

## 4. 资金与治理分片

- [x] 4.1 M10 取数/错误信封单源 obskit(quota 超时归类 timeout=语义修正)。
- [x] 4.2 M17 observe 读放大 3×→1×(读库计数测试)。
- [x] 4.3 L7 系:semantic put 锁外回读/health Close 幂等/IsTier 删/quota 死参/oauth respLimit。

## 5. 装配与配置分片

- [x] 5.1 M8 价目域下沉 metering/pricing_build.go + settlement 物化单点。
- [x] 5.2 L1 七件微破口(legalCurrency/TTL/wasm MiB/内联 SQL/embedder DTO/quota 零 goroutine/balance nil 守卫)。
- [x] 5.3 ratelimit.For 工厂 + redis ctx 注释 + M14 删 middleware.go 死文件。
- [x] 5.4 L2 example.yaml 失实行修正 + client_secret 样例 + 环境变量说明。

## 6. web 分片

- [x] 6.1 M11 useApiQuery/useManaged 单源 + 五页迁移 + 三页补守卫;W2 Pricing 加载态;W4 errorMessage;W5 Keys 双车道;W6 Overview 部分失败;W7 dateToLocalInput。

## 7. 开放决策项销案(2026-12-28)

- [x] 7.1 命令 pending 重投互斥:锦官源码取证(at-least-once/ack 409 幂等/action 幂等);UpdateControlCommandResult 终态守卫 + ErrCommandNotPending + handle 哨兵分支 + 投递语义契约注释。
- [x] 7.2 sdk::rewrite_json 提前下沉,两样例插件迁移为消费方。

## 8. 最终验收

- [x] 8.1 `make check` exit 0(vet/lint 0 issues、race 35 包、覆盖率 76.4% 过闸、spec-check、plugin-check、web 全链路+e2e+size gate);集成收尾修 lint 15 项;突变自检 12+ 轮全红→绿;新增测试 ~60 个。
