# Design

## Context

`internal/presets.Catalog` 是管理预设只读接口和控制台供应商表单的单一数据源。现有 `gemini` 适配器负责构造 Google v1beta 请求 URL 并注入 `x-goog-api-key`。问题背景与冒烟证据见 `proposal.md`。

## Goals / Non-Goals

**Goals:** 让用户复制的 Gemini 配置与原生适配器及当前实测模型一致。

**Non-Goals:** 改变适配器协议、接口响应结构、供应商页面行为或依赖集合。

## Decisions

- 只更新现有 Gemini 目录项，不增加第二份数据或厂商专属工厂。目录和测试继续共用同一来源。
- `BaseURL` 保持 Google 原生 v1beta 根地址，`Adapter` 使用 `gemini`；模型路径和 `x-goog-api-key` 由适配器构造。
- 使用通过翻译出站、原生直通、流式和非流式 smoke 的 `gemini-3.5-flash-lite`。旧推荐模型对新用户返回 404。
- 保持 `skip_specs: true`：原生适配器行为已有规格覆盖，`docs/provider-presets.md` 明确是运营参考，接口结构没有改变。

## Risks / Trade-offs

- **Google 可能撤下或改名推荐模型** → 再次更改目录模型前先跑真实上游 smoke；目录测试会检查当前推荐值。
- **已复制的配置不受影响** → 只有新复制的预设使用新模型；回滚时恢复旧目录项及对应测试、文档值。

## Migration Plan

无需迁移数据或新增依赖。回滚时恢复原 Gemini 预设字段，并同步恢复测试和文档值。
