# Tasks

## 1. 执行前置

- [x] 1.1 复核当前 `HANDOFF.md`、`docs/ROADMAP.md` 与当前 phase plan；只有前序阶段所有验收判据和 `make check` 全绿后才开始本变更，记录核查结果。2026-12-17 核查：历史 HANDOFF 记 Phase 0–4 全部完成，Phase 3 含真上游换道实录；当前 Phase 5 的 T5.2/T5.6 仍待跨仓/发版证据，不属于前置阶段；当前 `make check` 全绿，`docs/v1-release-checklist.md` 记 `make chaos` exit 0。

## 2. 修复请求内生命周期

- [x] 2.1 先为 embeddings、images、多模态 embeddings 编写确定性拓扑热替换回归测试，令拓扑在候选/key 选定后、attempt 开始前切换；确认旧实现可复现旧池与新 adapter/client 混用，再将入口快照传入 attempt 并验证一次请求始终使用同一快照，最后运行 `go test ./internal/proxy` 与 `make check`。回归测试先红后绿。
- [x] 2.2 先编写 embeddings 多候选计量回归测试，覆盖首候选失败、次候选成功，并断言记录按 attempt 顺序及时提交、首 attempt 耗时不含后续候选；再移除循环级 defer、在单次 attempt 收尾记录，运行 `go test ./internal/proxy` 与 `make check`。回归测试先红后绿。

## 3. 收敛稳定共性

- [x] 3.1 为三条非 chat lane 的真实 attempt 收尾编写失败与成功用例；抽取只负责半开名额释放、health 结果回写和 key 结果回写的强类型辅助函数，保留 lane 候选过滤及终结出口，运行 `go test ./internal/proxy` 与 `make check`。

## 4. 管理出站 client 生命周期

- [x] 4.1 先编写代理 URL 连续热替换回归测试，覆盖同 URL 共用、旧 URL 清理、启动余额绑定 URL 保留及零声明渠道默认 client；实现应用生命周期内的出站 client 注册器和空闲连接回收，验证缓存规模受活跃拓扑与启动余额绑定限制，运行相关代理/余额测试与 `make check`。
- [x] 4.2 增补设计说明，明确余额查询器保持启动时绑定、代理缓存回收不改变余额重绑时机；运行 `openspec validate refactor-proxy-lanes-and-composition` 与 `make check`。

## 5. 整理文件职责

- [x] 5.1 将 `cmd/muniu/main.go` 中职责独立的装配辅助迁移到同包文件，不改符号、依赖方向或运行顺序；运行 `go test ./cmd/muniu` 与 `make check`。
- [x] 5.2 将 `internal/config/config.go` 按配置类型、加载/环境展开、校验职责迁移到同包文件，保留校验单一来源；运行 `go test ./internal/config` 与 `make check`。

## 6. 最终验收

- [x] 6.1 对照 GoF 23 模式矩阵和所有现有代理/计量/出站代理规格复核实现，确认无外部契约、配置、schema、依赖或包边界变化；运行 `make check` 并将命令与原始结果写入 `HANDOFF.md` 验收记录区。

## Workflow follow-up

- 通过质量门禁后，再按仓库 OpenSpec 流程归档变更。
- 任何 Git 写操作（`add`、`commit`、`push`、`tag`）均须逐次取得用户明确指令。
