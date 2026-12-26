# Tasks

## 1. DTO 单源

- [x] 1.1 新增 `internal/protocol/dto.go`：`ChatToolCall`/`NewChatToolCall`、`ToolCallDelta`、`EnvMessage`/`EnvToolCall`、`FunctionTool`，四处重复 struct（adapter/bridge/anthropic.go、adapter/gemini.go、protocol/responses.go、protocol/anthropic_in.go）删除改别名，`go build ./...` 通过。2026-12-25 完成，wire 形态由 dto_test 逐字节钉住。
- [x] 1.2 补 `internal/protocol/dto_test.go`：wire 形态逐字节断言、ToolCallDelta 带/无 id 解析、方言键表去重与非空、三族代表键在表内、心跳判定边界。5 测试全绿。

## 2. 方言键与心跳单源

- [x] 2.1 `CacheReadKeys` 单源：proxy/cache_affinity.go `extractCacheRead` 与 adapter/openai.go `NormalizeUsage` 平铺回落共用键表，注释互指；adapter/gemini.go、bridge/anthropic.go、openai.go 心跳判定收敛 `protocol.IsSSEHeartbeat`。`go test ./internal/adapter/... ./internal/proxy/` 全绿。

## 3. 币种单源

- [x] 3.1 `metering/settle.go` 新增 `ValidCurrency`/`DefaultSettlement`；admin/pricing.go、cmd/muniu/pricing.go、main.go（两处缺省）、internal/config/validate.go、internal/proxy/proxy.go+cache.go、internal/balance/service.go、internal/metering/estimate.go、cmd/tokenctl/main.go 全部改引单源；tokenctl 符号映射（¥/$）属展示差异保留 case 结构。`go build ./...` + tokenctl 编译通过。

## 4. 管理面与死代码

- [x] 4.1 admin/operators.go `ScopeGlobal`/`ScopeTenant` 常量 + `Actor.IsGlobal()`，9 处字面量替换；admin 包测试全绿（scope_matrix 证明行为等价）。
- [x] 4.2 删 `cmd/muniu/control.go` `buildControlRuntime`（纯转发）、`internal/quota/volc.go` `finiteAFP`/`volcSigningKey`（无调用包装，签名链内联 signedRequest）；quota 测试全绿。

## 5. 测试缺口

- [x] 5.1 新增 `internal/obskit/obskit_test.go`：V4 签名原语固定向量、HostOf/Origin/RFC3339/Default 三件/SortKeys、FetchJSON httptest 全分类（bearer/rawAuth/credential/http/parse/network/UseNumber 纪律）、ParseFloat64 NaN/Inf 拒绝。覆盖率 0%→97.3%，覆盖率门禁恢复 PASS（total 75.4%）。

## 6. 最终验收

- [x] 6.1 `make check` 退出码 0 全绿（vet/lint/deadcode/licenses/secrets/doclink/infra-lint/race+覆盖率/plugin-check 40 项/web 全链路含 size gate）；改动 34 文件 +349/−712，净删 363 行。
- [x] 6.2 前端 useResource 判定不改（记录）：10 页面逐页取证，差异真实（分页游标/防乱序序号/延迟重取/initialRead 缓存/静默降级面），统一 hook 参数化后比直接代码更长，命中「重复仅为表面相似、抽象成本高于收益」排除标准；各页已有 .test.tsx 验证。
