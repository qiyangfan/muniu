# Proposal: llm-usage-provenance（muniu 计费来源口径修正）

## Why

`data-plane-metering-sink` 的“控制面用量与健康上报”写“LLM token/费用 SHALL 以 muniu
为唯一来源”。这句话作为**计费行**的来源约束成立，但作为“LLM 用量只能由 muniu 报”的
普适规则不成立：kongming ADR-007 已把官方直连定为一等公民，直连用量不存在 muniu 的
`UsageRow`。锦官同名 change 已把接收面拆成“计费行只 muniu；直连 LLM 非计费事件可观测”，
kongming 同名 change 负责直连上报。muniu 的 spec 必须同步收窄为“计费行唯一来源”，否则
三仓 spec 互相矛盾。

## What Changes

- 修改 `data-plane-metering-sink` 的“控制面用量与健康上报”：LLM **计费行**（`/ingest/usage`）
  以 muniu 为唯一来源；直连生产方的 LLM 非计费观测事件走 `/ingest/events`，不属于 muniu
  的计费职责，也不产生 `UsageRow`。
- 对齐 `docs/design/control-plane-client.md` 与契约登记表
  `contracts/control-plane-wire.v1.yaml` 的“计费行”表述；与 jinguan/kongming 同名
  `llm-usage-provenance` change 互引（jinguan 已归档）。
- 无代码、无配置、无 schema 变更；muniu 继续只报计费行与 health。

## Non-goals

- 不新增 muniu 的 LLM 事件上报；不改变 `UsageRow`/成本/钱包/缓冲语义。
- 不做直连 LLM 计费；不新增控制端点/scope。
- 不改 `/ingest/usage` 的 source=muniu 契约。

## Capabilities

### Modified Capabilities

- `data-plane-metering-sink`：LLM 计费来源与观测来源分离的口径。

## Impact

仅 spec/文档；无运行时影响。三仓同名 change 同步；muniu 的计费行行为不变。
