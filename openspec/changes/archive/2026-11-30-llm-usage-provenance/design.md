# Design: muniu 计费来源口径修正

## Context

- muniu `data-plane-metering-sink` 的“控制面用量与健康上报”要求
  “LLM token/费用 SHALL 以 muniu 为唯一来源”。
- 控制面宪章与 kongming ADR-007 的冲突已由 jinguan 同名 change 处理：
  `/ingest/usage` 是计费行 lane，只认 muniu；`/ingest/events` 接受直连生产方的
  `kind=LLM` 非计费事件；kongming 同名 change 负责直连上报与出口归因。
- muniu 的代码/行为不需要改：它继续以服务身份推送 `UsageRow`（含成本）与 health；
  直连 LLM 事件不经过 muniu。需要改的是 spec 的“唯一来源”措辞，避免把计费来源
  误读成全量观测来源。

## Goals / Non-Goals

### Goals

- 三仓对“LLM 计费行唯一来源 = muniu”达成一致表述；不产生 spec 冲突。
- 不改变 muniu 的任何运行时行为/契约/配置。

### Non-Goals

- 不让 muniu 上报直连 LLM 事件；不做计费扩展；不改 `UsageRow`。

## Decision

1. “LLM token/费用以 muniu 为唯一来源”收窄为“**LLM 计费行**以 muniu 为唯一来源”。
2. 直连生产方的 LLM 用量是**非计费观测事件**，由该生产方经 `/ingest/events` 上报；
   不进入 `usage_records`/钱包/账单，也不由 muniu 转发或代报。
3. muniu 的 health/usage 上报、缓冲、幂等、服务身份、`source=muniu` 不变。
4. 与 `jinguan`（接收面/契约，已归档）和 `kongming`（直连生产方）同名
   `llm-usage-provenance` change 互引；共享宪章 `CONTROL-PLANE-BOUNDARY/PROJECT` 的
   用量口径由 jinguan change 任务修正；三仓归档前各跑
   `openspec validate --all --strict`。

## Risks / Trade-offs

- 纯口径变更，无运行时风险；若文档不同步，读者可能继续按旧规则理解。缓解：spec/契约/
  runbook 同步、三仓互引。
- 不改变计费边界：直连用量仍不计费；未来要计费另立定价 change。

## Migration Plan

无代码/数据迁移；仅 spec/文档。回滚 = 恢复旧措辞（不推荐，会与另两仓冲突）。
