# Proposal

## Why

结构审查（owner 指令：全量修复）发现同一数据结构/判定规则在多文件重复维护：chatToolCall 四份、缓存读方言键读写两侧各背一份靠注释互指、SSE 心跳判定三处、币种缺省值与取值域散布 8+ 文件、admin 作用域字面量比较 9 处、纯转发/无调用包装死代码 4 个、obskit 包零测试导致覆盖率门禁 FAIL。重复定义随迭代持续漂移（改一侧漏一侧），死代码包装误导维护者。

## What Changes

- 新增 `internal/protocol/dto.go` 作为共享 DTO 单源：`ChatToolCall`/`NewChatToolCall`、`ToolCallDelta`、`EnvMessage`/`EnvToolCall`、`FunctionTool`、`CacheReadKeys`、`IsSSEHeartbeat`；`internal/protocol`（responses/anthropic_in/gemini）与 `internal/adapter`（openai/gemini、bridge/anthropic）删除各自的重复定义改用单源（本包保留类型别名缩小调用面）。
- 币种收敛：`internal/metering/settle.go` 新增 `ValidCurrency`/`DefaultSettlement`，config 校验、cmd/muniu 装配（main/pricing）、proxy/balance/estimate/cache 缺省值、tokenctl 展示全部改引单源。
- `internal/admin/operators.go` 新增 `ScopeGlobal`/`ScopeTenant` 常量与 `Actor.IsGlobal()`，替换 9 处字面量比较。
- 删除死代码：`cmd/muniu/control.go` `buildControlRuntime`（纯转发）、`internal/quota/volc.go` `finiteAFP`/`volcSigningKey`（无调用包装）。
- 补 `internal/obskit/obskit_test.go`（9 测试，覆盖率 0%→97.3%）；补 `internal/protocol/dto_test.go`（5 测试钉 wire 形态与方言键表）。
- 前端数据加载模式判定不改（排除标准命中：重复仅为表面相似，页面间分页/防乱序/延迟重取/静默降级差异真实，统一 hook 参数比直接代码更长）。

## Capabilities

无（纯内部实现收敛，外部可观察行为不变：请求/响应/流式/计量/管理面契约均零变化，测试全绿证明）。

### New Capabilities

无。

### Modified Capabilities

无。

## Impact

- 代码：`internal/protocol`、`internal/adapter`(+bridge)、`internal/proxy`、`internal/metering`、`internal/config`、`internal/admin`、`internal/balance`、`internal/health`、`internal/quota`、`internal/store`、`cmd/muniu`、`cmd/tokenctl`，共 34 文件 +349/−712。
- 新增文件：`internal/protocol/dto.go`(+test)、`internal/quota/balance_projection.go`(+test)、`internal/obskit/`(+test)。
- 对外 API、配置结构、数据 schema、错误信封、依赖集合、包边界均不变；依赖方向遵守 protocol 为 DTO 单源、obskit 为叶子包的既有约束。
- 判定不改项与理由已记录 tasks.md 6.2。
