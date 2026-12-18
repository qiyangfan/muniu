# Tasks

## 1. 数据读取与页面入口

- [x] 1.1 先写 API 方法路径测试与额度页数据测试，再用生成的 `QuotasResponse` 接入 `GET /admin/v1/quotas`；验证渠道→成员→窗口关联、重置时刻缺省显示和 0% 原值展示；确认未改 OpenAPI 或后端。
- [x] 1.2 先写 GLOBAL/TENANT 导航回归测试，再加入「套餐额度」页签；验证 GLOBAL 可见入口、TENANT 不可见且原有租户页签保留。

## 2. 状态与视图

- [x] 2.1 先写已知/未知额度源、窗口和采集方式映射测试，再实现分组与显示；验证 `__account__`、`% 剩余`、0 值、缺省 `reset_at` 和时间格式。
- [x] 2.2 先写首次加载、空来源、已配置无观测、有效/陈旧、首次读取失败、重读失败保留数据与重试测试，再实现对应视图；验证 `stale` 只读服务端值，重新读取只调用总览 GET。
- [x] 2.3 按前端宪法使用 `DataList` 完成桌面表格和窄屏卡片，并修正主导航容量；验证 375/768/1280 × 亮暗两态下字段可读、导航不换行裁切、无主题色违规且不写 `web/dist`。

## 3. 集成验收

- [x] 3.1 运行并通过 `pnpm typecheck && pnpm lint && pnpm lint:css && pnpm knip && pnpm test && pnpm format:check` 与 `pnpm exec vite build --outDir /tmp/dist-check`；再运行 `make check`。确认无新增依赖、无 OpenAPI 漂移且未写入 `web/dist`。
