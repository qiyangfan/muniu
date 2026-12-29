# Tasks

## 1. 页面按需加载

- [x] 1.1 将十个管理页改为动态加载，按主体范围预载默认页，并为导航预取、加载状态和失败恢复提供入口；用 Web 单元测试和 E2E 回归验证。

## 2. 构建体积门禁

- [x] 2.1 分开限制入口 JS、全部 JS 和 CSS 的 gzip 体积，要求 `assets/` 下每个产物都被覆盖；运行 `make check`，确认入口 90,224/110,000 B、全部 JS 283,137/300,000 B、CSS 8,235/9,000 B。

## Workflow follow-up

- 将 `runtime-console` delta 同步到主规格并归档本变更。
- 重写本地 HANDOFF，提交本轮文件，推送 `main` 并确认 CI 结果。
