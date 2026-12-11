# Tasks

## 1. 裁决记录与配置契约

- [x] 1.1 写 `docs/adr/0029-quota-aware-keypool.md`:额度档案统一形态、策略缺省零变化、订阅 429 证据冷却、逐家证据门控四条裁决与备选否决;`make doclink` 通过
- [x] 1.2 config:`providers[].quota.kind` 与 `providers[].key_strategy` 值域、配对校验(claude-oauth 仅 oauth 渠道、bearer 系仅 bearer 渠道、volc-ark 账户级)、YAML 与控制面共享校验函数——先写失败测试(非法值/配对错误/两源同判)再实现;`muniu.example.yaml` 补注释样例
- [x] 1.3 `control.Provider` 增 Quota/KeyStrategy 字段并接拓扑校验;快照字段缺席回落缺省(weighted/none)用例通过

## 2. 存储迁移

- [x] 2.1 迁移 0026 建 `member_quotas`(额度源 kind/渠道/成员/窗口种类/剩余度/重置时刻/观测时刻/来源)+ store 访问器(upsert/按渠道与 kind load/拓扑孤儿及旧 kind 对账清理);部分窗口更新保留未返回行原观测时刻;往返/部分更新/源切换隔离/孤儿清理测试通过
- [x] 2.2 迁移 0027 加 `usage_logs.upstream_key_id` 与 `(provider, upstream_key_id, created_at)` 索引 + 按成员已结算消耗聚合(只计非空行);NULL 旧行不参与聚合的用例通过

## 3. keypool 策略与证据冷却(测试先行)

- [x] 3.1 池内窗口档案状态与注入回调(观测入池/余额投影),陈旧判定;持久化沿用 ≥5min 规则,重启恢复与热替换保留用例通过
- [x] 3.2 策略注入骨架:缺省 weighted 与现状 smooth WRR 固定序列逐字节回归比对通过;策略只改 Pick 排序、状态机迁移与 weighted 一致的契约用例通过
- [x] 3.3 sequential:先写失败测试(队首可用恒选/冷却顺延/恢复回队首)→ 实现 → 突变验证(破坏顺序判定测试须变红)
- [x] 3.4 least_used:归因消耗升序、并列按权重、NULL 不偏置;突变验证(把 NULL 计为已用须变红)
- [x] 3.5 remaining:剩余度降序(多窗口取最紧)、余额代理(币种不一致回落权重)、陈旧视同无档案、低剩余度零状态迁移、模型分摊窗口不进择号;突变验证(去掉陈旧过滤须变红)
- [x] 3.6 soonest_reset:最早未来重置升序、已过重置/陈旧档案视同无键回落权重、零状态迁移;突变验证(去掉已过重置过滤须变红)
- [x] 3.7 订阅 429 证据冷却:有档案无 Retry-After → 最早未来重置时刻(可超 30min 上限)、无证据回落阶梯、带 Retry-After 优先、重启恢复;failover 判定表既有全格用例零改动通过

## 4. metering 归因写入

- [x] 4.1 attempt 上下文携带池成员 ID,落账行写入 `upstream_key_id`;fake 上游断言失败/成功 attempt 行各归属实际成员;既有每 attempt 落账语义不变

## 5. balance 衰减根修

- [x] 5.1 逐 key 有效余额衰减改按归因消耗(币种一致守卫);双 key 渠道各自衰减不再双计的用例先红后绿

## 6. quota 观测

- [x] 6.1 `internal/quota` 包骨架:Querier 接口、逐 key/账户级构造、结果归一(窗口种类/percent/reset_at/来源),归一单测通过
- [x] 6.2 GLM querier(裸 Authorization 值形态、CN/国际域同路径)+ conformance fixture;解析失败零副作用用例通过
- [ ] 6.3 MiniMax Token Plan querier(`/v1/token_plan/remains` 主查,官方 `/backend/account/token_plan/remains_percent` 兼容回退);数值剩余百分比与旧已用百分比两形态、status 1/2/3 测试通过;【待确认:需真实账号/API Key 补真机 fixture】
- [x] 6.4 MiMo querier(token_plan)+ fixture;`v1/platform/balance` 现金/赠金/信控余额不并入本能力(登记 provider-balance-alerting 值域后续 kind),说明入 example yaml
- [x] 6.5 OpenCode Go querier(rolling/weekly/monthly 三窗口)+ fixture;用例通过
- [x] 6.6 volc-ark 账户级 querier(官方 GetAFPUsage 四窗口,Access-Key 签名复用 volc-bss 机制、哨兵行);零池副作用与模型分摊窗口不进择号用例通过
- [x] 6.7 quota 评估循环(启动一轮/间隔评估/手动 refresh 合流/失败留痕不冷却)+ cmd/muniu 装配接线;循环契约测试通过
- [x] 6.8 被动捕获:anthropic oauth 出站读 `anthropic-ratelimit-unified-*` 头经观察者接口入池并有界异步落库;响应字节零改动回归、头缺失零档案覆写、重启恢复用例通过

## 7. 管理面与契约

- [x] 7.1 admin 额度总览端点(渠道→成员→窗口+陈旧态,鉴权回归)+ `contracts/openapi.yaml` 与 api-types 同步,漂移双向比对测试通过

## 8. 文档与全量门禁

- [x] 8.1 `docs/design` 回填(proxy-and-streaming 调度策略与证据冷却节、upstream-adapters 捕获点、data-and-config 迁移记录);`make doclink` 通过
- [x] 8.2 `make check` 全绿(EXIT 与日志 REAL-EXIT 核对,含 race/覆盖率/lint/secrets/web-check);验收证据贴 HANDOFF 验收记录区

## Workflow follow-up

- 真机冒烟(各家套餐查询 + Claude 头捕获)挂凭据外部条件,证据齐后补 HANDOFF 验收记录;未实证前文档不得声称已验证
- 控制台额度页面为后续独立小 change(遵循前端宪法门禁)
