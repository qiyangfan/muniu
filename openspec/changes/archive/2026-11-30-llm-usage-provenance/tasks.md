# Tasks

## 1. 口径与文档

- [x] 1.1 修改 `data-plane-metering-sink`“控制面用量与健康上报”：LLM **计费行**以 muniu 为唯一来源；直连 LLM 非计费事件由生产方上报，不由 muniu 承担。验证：delta 保留原 3 场景并新增「直连观测事件不由 muniu 代报」；`openspec validate --all --strict` 40/40。
- [x] 1.2 对齐 `docs/design/control-plane-client.md` 与契约登记表 `contracts/control-plane-wire.v1.yaml` 的“计费行”表述（不改变 $/schema/行为）。验证：design §5 与 wire 契约 `/ingest/usage` summary 改为「计费行」口径；仅文本，字段/schema 未变，`TestWireContract_*` 随 make check 绿。
- [x] 1.3 与 jinguan/kongming 同名 `llm-usage-provenance` change 互引；三仓归档前复查 `--specs --strict`。验证：README/design/proposal 互引 `jinguan`/`kongming` 同名 change（接收面先上、生产方后开）；三仓 strict 复查 40/40、28/28、69/69。

## 2. 验收

- [x] 2.1 `openspec validate --all --strict` 通过；`make doclink spec-check` 绿。验证：strict 40/40；doclink 398 篇；`make doclink spec-check` EXIT=0。
- [x] 2.2 确认无代码/配置/schema diff；`make check` 不需因本 change 重跑（记录为 spec-only）。验证：本 change diff 仅 Markdown 与契约 summary 文本（change 目录 5 篇 + `docs/design/control-plane-client.md` + wire summary），无 Go/配置/schema；全量 `make check` 作为会话总门禁 EXIT=0（覆盖率 75.4%），未引入代码改动。
