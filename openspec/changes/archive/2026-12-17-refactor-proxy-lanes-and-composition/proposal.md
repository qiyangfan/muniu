# Proposal

## Why

多个非流式代理 lane 各自维护候选循环，复制了取 key、预算、健康准入、attempt 和 key 状态回写等流程；embeddings 的记录时机和三个 lane 的拓扑读取还偏离了已有设计约束。随着协议 lane 增加，这种逐次复制会扩大行为漂移面，使局部修复难以保持一致。

## What Changes

- 修复 embeddings、images、多模态 embeddings 在一次请求内混用不同拓扑快照的实现偏差。
- 将 embeddings 的计量提交约束到单次 attempt 生命周期，保持失败换道时每次真实上游尝试及时形成独立记录。
- 评估并收敛相似 lane 的候选编排机械步骤；仅抽取真正共享的状态转换，保留各 lane 的能力判定、响应透传和耗尽出口。
- 按职责整理代理装配根与配置实现文件，先做同包文件拆分；不新增导出接口、包边界或依赖。
- 审查出站代理 client 缓存与拓扑生命周期的关系，给出有证据的所有权和释放方案，维持探针、余额及推理的现行代理语义。
- 以 GoF 23 种模式作适用性盘点，确认现有模式的职责边界，并把不适用或会造成过度抽象的模式明确排除。

## Capabilities

### New Capabilities

无。

### Modified Capabilities

无。该变更只收敛内部实现，外部可观察行为继续遵守现有能力规格。

## Impact

- 代码：`internal/proxy`、`cmd/muniu`、`internal/config` 及相应测试。
- 契约依据：代理生命周期、failover、每 attempt 计量、images、多模态 embeddings、出站代理和适配器分类的现有设计文档与 OpenSpec。
- 对外 API、配置结构、数据 schema、错误信封、依赖集合和包边界均保持不变。
- 不适用引入通用 DI/Builder/工作流框架；不以“覆盖 23 种模式”为目标。
