# Proposal

## Why

owner 指令全仓结构审查(含分期补丁腐化识别 + GoF 适配分析)。审查发现:proxy 三条入站翻译链各复制 SSE 拼帧/错误探测/非 2xx 五连模板(六处);health 六张平行 map 键空间交错致 GC 不全(热替换后幽灵残留、别名窗口无 GC 泄漏);control.Close 无关闭预算可拖死退出链;admin 作用域与命令状态词表在 store/admin/control 三处字面量双定义漂移;余额计量侧 credit 格式化双实现、V4 签名组装双份、语义缓存准入阈值写读两侧同值双判。

## What Changes

- proxy 分片(P1–P6):新增 `internal/proxy/sse.go`(splitSSEFrames/errorEnvelopeMsg/streamInterruptedMsg,三链共享)、`non2xx.go`(absorbNon2xx 单点归类,stash 参数表达直通域暂存透传)、`writer_core.go`(writer 六胞胎公共帧处理);native.go rebuildInboundRequest 收敛入站体替换三连;chat 跳因散 bool 收敛 `skipped map[skipKind]bool`;images 插件钩子接入 rewriteModelHook 公共链(**行为对齐修复**:留痕头时序违反 plugin_hook.go:87-89 契约+白名单外请求白跑插件);metering.go submitMeterRow 落账尾段收敛。
- 收尾四项(F4/F9/scope/词表):health 六平行 map 收拢 `channelState`/`aliasState` 聚合(GC 双键空间全清,修别名幽灵残留与窗口泄漏);control.Close 补 15s 关闭预算(nil 安全、幂等);admin scope 常量下沉 `store.ScopeGlobal/ScopeTenant`;命令状态词表单源下沉 `store.CommandStatus*`。
- 余额计量第 7 片(P7–P9):删 balance/format.go FormatCredits 双实现(9 调用点改引 metering.FormatPrice);删 balance/volc.go hexSha256/hmacSHA256 死包装,签名骨架下沉 `obskit.V4SignParams`(volcsign.go);语义缓存准入阈值单源 `semantic.MaxCacheableInputTokens/MaxCacheableTemperature/SemanticTopK`。
- 连带:mise.toml go = "1.26.9"→"1.27"(恢复 c3190be 曾夹带的未声明降级);AGENTS.md 目录地图补全 internal 实际包列表;新 lint 工具链暴露的 4 行 lll 与 keys.go QF1002。

## Capabilities

无(纯内部实现收敛)。images 插件链序为行为对齐修复(原实现违反既有契约),非契约变更。

### New Capabilities

无。

### Modified Capabilities

无。

## Impact

- 代码:internal/proxy、internal/health、internal/control、internal/admin、internal/store、internal/balance、internal/semantic、internal/obskit、internal/quota、internal/adapter、internal/config、internal/auth、internal/ratelimit、internal/serviceapi、internal/server、internal/breakglass、cmd/muniu,共 72 文件 +1528/−1095(收敛删减 1095 行,新增共享模块与回归测试 1528 行,含归档记录)。
- 新增文件:`internal/proxy/sse.go`、`non2xx.go`、`writer_core.go`、`internal/obskit/volcsign.go`;新增测试:sse/non2xx/writer 相关、images_plugin_rewrite_test.go、topology_fields_test.go、middleware_test.go、volcsign_test.go、移除别名 GC/Close 幂等/词表对拍 3 项。
- 登记暂不重构:V4 签名组装 balance/quota 各一份已收敛 obskit 骨架;两套 LRU 亲和表等 8+7 项附排除证据,登记于 HANDOFF 验收记录。
