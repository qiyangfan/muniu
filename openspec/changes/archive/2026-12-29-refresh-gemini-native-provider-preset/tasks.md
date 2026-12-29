# Tasks

## 1. Gemini 预设与说明

- [x] 1.1 将内置 Gemini 预设指向原生 `gemini` 适配器、v1beta 地址、`GEMINI_API_KEY` 与已冒烟通过的模型，并用 `TestCatalog_Gemini使用原生协议预设` 校验四项值。
- [x] 1.2 修正鉴权注释和 Gemini 文档标题层级；用 `make check` 验证格式与文档链接。

## 2. 历史任务记录

- [x] 2.1 在归档任务清单记录 Google 原生四路 smoke 通过，标明旧模型对新用户返回 404。
- [x] 2.2 按 owner 决定与已通过的 GitHub CI 关闭相关历史事项，并保留 MiniMax 订阅 fixture 未完成项；核对 `openspec validate --archived` 结果为仅该项未完成。
