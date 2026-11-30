# llm-usage-provenance

muniu 只修正口径：LLM **计费行**以 muniu 为唯一来源；直连生产方的 LLM 非计费
观测事件由生产方上报，不由 muniu 转发。无代码/配置/schema 变更。
跨仓互引：`jinguan` 同名 `llm-usage-provenance` change（已归档；`/ingest/usage` 计费行
只认 muniu，`/ingest/events` 接收直连非计费事件）、`kongming` 同名 change（直连生产方
出口归因与上报）。上线顺序：接收面先上、生产方后开；三仓归档前各跑
`openspec validate --all --strict`。
