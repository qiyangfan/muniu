# Proposal

## Why

控制台把十个管理页和 Recharts 等重页面依赖都装进同一个入口脚本，首屏需要下载整套管理页面。改成按需加载后，入口 JS gzip 只有 90,224 B；但原体积门禁只接受单入口文件，必须扩展为检查入口、全部 JS 分块和 CSS，并确保每个产物都被覆盖。

## What Changes

- 控制台按登录主体范围加载默认页，其他页面在选择或导航预热时按需加载。
- 页面异步加载时显示状态；分块加载失败时显示错误提示和刷新重试入口。
- 生产体积门禁分别检查入口 JS、全部 JS 与 CSS 的 gzip 体积，并拒绝未纳入检查的构建产物。

## Capabilities

### New Capabilities

无。

### Modified Capabilities

- `runtime-console`：补充管理页按需加载、预热和生产构建体积门禁要求。

## Impact

涉及 `web/src/App.tsx`、`web/.size-limit.json` 和 `web/scripts/size-gate.mjs`。不改 API、不新增依赖；使用 Vite 默认动态分包。门禁上限为入口 JS 110,000 B、全部 JS 300,000 B、CSS 9,000 B，均按 gzip 字节计算。
