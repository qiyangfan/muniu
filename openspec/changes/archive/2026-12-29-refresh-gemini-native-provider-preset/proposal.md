# Proposal

## Why

内置 Gemini 预设仍推荐 `gemini-2.5-flash`，真实原生冒烟确认它对新用户返回 404；同一轮核对已验证 `gemini-3.5-flash-lite` 可用。预设文档的 Gemini 小节层级也把原生端点放在 OpenAI 兼容端点下面，容易让配置者选错接入方式。

## What Changes

- 将内置 Gemini 预设固定为 Google 原生 `gemini` 适配器、v1beta 基址、`GEMINI_API_KEY` 和真机验证通过的 `gemini-3.5-flash-lite`。
- 测试锁定预设的适配器、地址、凭据变量和模型；修正鉴权注释及文档标题层级。
- 在既有归档任务清单中记录 Gemini 原生 smoke 结果，并按 owner 决策和已通过的 CI 关闭相关历史事项。

## Capabilities

### New Capabilities

无。

### Modified Capabilities

无。现有 `gemini-native-outbound` 规格已覆盖原生适配器、端点和鉴权；`docs/provider-presets.md` 明确是运营参考。本变更只更新目录数据和记录，不改变协议或 API 结构，因此 `.openspec.yaml` 声明 `skip_specs: true`。

## Impact

- `internal/presets` 的内置目录与单元测试；管理 API 返回的预设数据字段值不变更结构。
- `docs/provider-presets.md` 和已归档 OpenSpec 任务清单。
- 依赖与数据库 schema 均不变。
