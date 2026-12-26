# Tasks

## 1. proxy 分片(P1–P6)

- [x] 1.1 P1 SSE 分帧/错误信封探测收敛 `internal/proxy/sse.go`:splitSSEFrames/errorEnvelopeMsg/streamInterruptedMsg,三条入站翻译链(messages/responses/gemini)writer 共享,协议差异留在各自 feedFrame。
- [x] 1.2 P2 非 2xx 处理六处模板收敛 `internal/proxy/non2xx.go`:absorbNon2xx 单点「分类→欠费证据→状态落账→Retry-After→可读 message→Warn」,body 由调用方读好传入、stash 参数表达直通域暂存透传。
- [x] 1.3 P3 canonical 入站体替换三连收敛 native.go rebuildInboundRequest。
- [x] 1.4 P4 chat 跳因散 bool 收敛 `skipped map[skipKind]bool`。
- [x] 1.5 P5 images 插件钩子接入 rewriteModelHook 公共链(行为对齐修复:留痕头时序违反 plugin_hook.go:87-89 契约+白名单外请求白跑插件,链序与 embeddings/multimodal 对齐),新增 images_plugin_rewrite_test.go 锁 403 无留痕头+插件恰一次。
- [x] 1.6 P6 落账尾段收敛 metering.go submitMeterRow(images 保留自己 RowParams)。

## 2. 收尾四项

- [x] 2.1 F4 health 六平行 map 收拢 `channelState`/`aliasState`(manager.go):状态机+被动窗口+探针轮换+半开在途按渠道名聚合,别名窗口+触发态+触达时刻按别名聚合;GC 双键空间全清(修 aliasFiring/probeIdx/trialInflight 幽灵残留+别名窗口泄漏),补移除别名状态过期清理回归测试。
- [x] 2.2 F9 control.Close 补 15s 关闭预算(runtime.go):超时 Warn 继续退出,closeOnce 幂等,nil/零值接收者安全,补幂等+预算内退出测试。
- [x] 2.3 admin scope 常量下沉 `store.ScopeGlobal/ScopeTenant`,admin 经别名引用,validateScope 改常量比较(消 2026-12-25 HANDOFF 双定义开放项)。
- [x] 2.4 F5 命令状态词表单源下沉 `store.CommandStatusPending/Acked/Failed`,control 经别名引用,store 统计 map 字面量消掉,补词表对拍测试。

## 3. 余额计量第 7 片(P7–P9)

- [x] 3.1 P7 删 balance/format.go FormatCredits,9 调用点改引 metering.FormatPrice(balance 已合法依赖 metering)。
- [x] 3.2 P8 删 balance/volc.go hexSha256/hmacSHA256 死包装,签名骨架下沉 `obskit.V4SignParams`(volcsign.go,补 volcsign_test.go),调用点只声明差异(方法/载荷/作用域/查询)。
- [x] 3.3 P9 语义缓存准入阈值单源 `semantic.MaxCacheableInputTokens/MaxCacheableTemperature/SemanticTopK`,proxy/cache.go 写侧改引,消写读两侧同值双判漂移。

## 4. 连带与工具链

- [x] 4.1 mise.toml go = "1.26.9"→"1.27"(恢复未声明降级);lint 工具链修复(删旧 2.13 二进制,mise 2.16 生效),新 lint 暴露 4 行 lll(runtime.go emptyCommandStats 收敛)与 keys.go QF1002(tagged switch)。
- [x] 4.2 AGENTS.md 目录地图补全 internal 实际包列表。

## 5. 最终验收

- [x] 5.1 `make check` exit 0 全绿(vet 0 issues/race test 35 包全 ok/覆盖率 75.4% 过闸逐文件下限/spec-check 40/40/plugin-check 40 项/web e2e+size gate);分片累计 72 文件 +1528/−1095(新增共享模块与回归测试抵消删减后净增 433 行)。
- [x] 5.2 登记暂不重构(附排除证据):V4 签名组装已收敛 obskit 骨架(n=2 产品域不同,第三家厂商接入时参数化 Signer);两套 LRU 亲和表、keypool 策略声明制/告警规则表驱动/价目原子换图为全仓范本,8+7 项登记于 HANDOFF。
