# 任务清单:出站面批次一

> 纪律:测试先行域(failover 判定/协议 quirk)先红后绿;每任务收尾 = 实现 + 测试 + `make check` 全绿 + 勾选。
> 顺序:批次内先桥接边界后 Gemini(互不依赖,可并行推进但各自独立收尾)。

## 1. 桥接工具多轮显式边界

- [x] 1.1 多轮标记检测纯函数(含 `role=tool` 或 assistant 带 `tool_calls`;tools 声明不触发)+ 桥接候选项资格豁免接线(failover 决策路径),结构化日志留痕;表驱动先红后绿(首轮 tools 放行/两类中途标记检出/非桥接候选不受影响)
- [x] 1.2 仅桥接可达时终态 400 `bridge_tool_roundtrip_unsupported` 信封(中文文案 + request_id);EMA 豁免钉子测试(豁免不计失败/不触发冷却);traffic-governance.md 判定表扩「候选适配性豁免」格
- [x] 1.3 e2e 钉子:多候选别名工具流量经非桥接候选服务成功(客户端无感);桥接独占别名得明确信封而非 upstream_error

## 2. Gemini 原生协议验收与旧兼容方案销项

> 裁决理由:①OpenAI 兼容层成熟,预期偏差风险低(轻形态设计的「quirk 只覆盖实测项」本就以最小成本为前提);
> ②中国大陆网络不可用 Gemini,实际部署零消费者。Gemini 为纯新增能力,搁置零沉没成本;
> 设计论述留档本 change design.md,未来若解锁按原设计走「轻形态 + 真上游冒烟先行」。
> `gemini-egress` spec delta 随 2026-09-13 裁决移除(不把未打算满足的 MUST 合入主 specs)。
>
> 2026-12-29 owner 更新：Gemini 使用 Google 原生格式；官方真上游冒烟已通过。旧 OpenAI 兼容计划现按过期方案销项。本节 2.2/2.3 勾选表示关闭旧方案，不表示另行实现其兼容层或价格项。

- [x] 2.1 Google 原生真上游冒烟(2026-12-29, `gemini-3.5-flash-lite`):`make smoke PROVIDER=gemini` 覆盖翻译出站/原生直通 × 流式/非流式;四路均 200,内容与 usage 归一通过。`gemini-2.5-flash` 返回 404(不再对新用户开放)。
- [x] 2.2 旧 OpenAI 兼容方案(quirk/fixture/能力目录声明)已销项:后续采用 2026-10-12 已实现的 Google 原生 Gemini 适配器;本 change 不另建兼容层 fixture。
- [x] 2.3 旧 OpenAI 兼容方案的价目录入/示例/适配矩阵更新已销项:本 change 不再维护该过期接入路径;native preset 已更新为实测模型。

## 3. 收尾

- [x] 3.1 upstream-adapters.md 桥接节改写:「登记限制」→「显式边界契约」(检测条件/豁免语义/信封格式);HANDOFF 验收记录贴证据
- [x] 3.2 终验:桥接边界场景已由本批测试覆盖;Gemini 直连部分随搁置撤销(2026-09-13)
