# Design

## Context

See `proposal.md` for motivation. 本方案遵守仓库执行契约：协议、错误信封、配置与 schema、接口签名及包边界不变；实现先恢复已有设计约束，再做有证据的内部收敛。

调研到的主要证据：

- `docs/design/proxy-and-streaming.md` 要求一次请求固定拓扑快照。chat 在入口读取快照并向 attempt 传递；embeddings、images、多模态 embeddings 也在入口读取，但 `attemptEmbeddings`、`attemptImages`、`attemptMultimodalEmbeddings` 又分别读取当前快照，可能让旧路由/key 与新 adapter/client 混用。
- `docs/design/metering.md` 要求每次上游尝试各自落一行。`runEmbeddingCandidates` 在候选循环体内注册函数级 `defer p.record(...)`；记录推迟到整个候选循环退出，之前 attempt 的 `total_ms` 会包含后续候选耗时，行提交顺序也与尝试顺序相反。images 在循环内记录，多模态 embeddings 在单次 attempt 结束时记录。
- `internal/proxy/embeddings.go`、`images.go`、`multimodal_embeddings.go` 的候选循环共享候选迭代、池选择、预算、健康准入和结果回写的机械步骤，但能力筛选、图片成本及最终错误响应并不相同。`internal/proxy/lane.go` 已集中预算、池耗尽和半开释放等稳定共性。
- `cmd/muniu/main.go` 有 1,630 行，`internal/config/config.go` 有 1,463 行，`internal/proxy/proxy.go` 有 1,324 行。前两者存在按职责拆成同包文件的空间；行数本身不是拆分目标。
- `cmd/muniu/main.go` 的 `outboundClientCache` 是进程级 `sync.Map`，按代理 URL 缓存并供探针、余额绑定共用。探针从当前拓扑动态取得 URL；缓存没有移除或关闭路径，因此连续 SIGHUP 更换代理 URL 后会保留历史 client。数据面每 provider client 则由 `topologySnapshot` 管理并在移除时关闭空闲连接。
- 余额查询器在启动装配时通过 `balance.ForWithClient` 捕获 client；`balanceSources` 后续动态读取 provider/key，但复用原绑定。现有规格规定代理覆盖推理、探针、余额三面，却没有明确规定 `proxy_url` 经 SIGHUP 改动后余额查询器是否重绑。本方案保留现有余额绑定时机；若要改变它，先单独裁决并更新规格。

## Goals / Non-Goals

**Goals:**

- 让所有请求内的候选、池、适配器和出站 client 来自入口处同一拓扑快照。
- 让每条真实上游 attempt 在自己的生命周期内完成记录。
- 只把稳定、无 lane 特定策略的 attempt 收尾机械步骤集中处理。
- 限定动态出站代理 client 的缓存生命周期，同时保留同 URL 共用和默认 `ProxyFromEnvironment` 行为。
- 让装配与配置代码可按职责定位，且保持同包、同 API。
- 用 GoF 23 种模式逐项判断适用性，防止为“覆盖模式”而引入抽象。

**Non-Goals:**

- 改写 failover 判定表、lane 错误信封、计量口径、图片成本或原生透传语义。
- 合并全部协议入口或创建可插拔的通用 lane 框架。
- 新增包、依赖、导出接口、Builder/DI 容器或全局服务定位器。
- 改变余额源配置和代理 client 的热重载时机。

## Decisions

### 1. 修复快照穿透，不改变请求语义

入口已选出 `topo` 后，将该快照显式传入 attempt。候选、认证模式、key pool、adapter 和 `clientFor(topo, provider)` 必须由同一快照提供。attempt 内禁止再次读取 `p.topo`。测试用可控屏障在路由/取 key 后提交新拓扑，证明在途请求继续使用旧快照；下一请求才使用新快照。

这恢复 `proxy-and-streaming.md` 和 `topology.go` 已写明的在途语义，不新增快照或配置契约。

### 2. 让计量跟随单次 attempt

embeddings 在每次 attempt 返回并完成 key/health 结果回写后立即记录，与 images 的每候选记录时机对齐；不在候选循环中累积 defer。保持一真实 attempt 一计量行、原有记录字段与错误归类不变。测试至少覆盖“首候选失败、次候选成功”，断言两行按尝试顺序产生，首行耗时不包含次候选耗时。

### 3. 保留 lane 状态机，只抽取统一收尾

不把三个候选循环塞进带大量回调的泛型 runner。它们的末端行为存在有意差异：images 只对最终交付计价；多模态 embeddings 在耗尽时优先返回最后一个上游原生错误；embeddings 使用自身的错误信封。能力筛选和插件/成本预检位置也不同。

将共同的 `runAttemptWithRelease`、健康结果回写和 key 结果回写收拢为一个小型、强类型的 attempt 执行辅助函数；候选过滤、预算分支、计量以及 lane 级终结函数仍留在各自文件。若实现前的对照发现辅助函数只会增加跳转而未消除重复，保留现有 `lane.go` 原语并跳过该提取，不以行数作为验收指标。

### 4. 代理 client 缓存显式归属和回收

把包级 URL→client 表改为应用生命周期内的 client 注册器。注册器继续让相同 URL 的探针/余额查询共用实例；随当前拓扑重算活跃代理 URL，并保留启动时余额绑定仍引用的 URL。移除 URL 时调用 `CloseIdleConnections` 并删除缓存条目；进程清理时关闭剩余条目。活跃请求不被强制中断。

client 查找仍以完整声明 URL 和固定拨号超时为配置依据；未声明渠道继续使用默认 client。此项只处理资源所有权，不改变余额绑定何时重建。通过多次热重载不同 URL 的测试，验证缓存大小受当前拓扑与静态余额绑定集合约束，并验证新旧代理路由与连接回收。

探针代理 URL 随每次已提交的拓扑更新；SIGHUP 和 managed 快照提交后都按新拓扑回收不再使用的 client。余额查询器只在启动装配时创建一次并绑定当时的 client，后续 `balanceSources` 虽然动态读取渠道与 key 快照，仍复用原查询器。注册器永久保留这些启动余额绑定 URL，热替换只回收未被当前拓扑或启动余额查询器引用的 client，不会重建余额查询器或改变其代理 URL；要让余额查询器跟随代理热更新，必须另行修改规格并验证。

### 5. 同包拆分装配与配置文件

按职责将 `cmd/muniu/main.go` 中互不依赖的装配辅助（例如 health、balance、quota、server middleware wiring）移动到同 package 文件；把 `internal/config/config.go` 中配置类型、加载/环境展开和校验职责拆到同 package 文件。保留 `cmd/muniu` 仅做装配，不把业务逻辑搬入入口；不创建新包，不变更字段可见性或调用签名。若移动会造成循环依赖或重复真相源，则缩小拆分范围。

### 6. GoF 23 种模式适用性矩阵

| 分类 | 模式 | 结论与证据 |
| --- | --- | --- |
| 创建型 | Abstract Factory 抽象工厂 | 不引入。没有需成组替换的多产品族；显式构造已足够。 |
| 创建型 | Builder 建造者 | 不引入通用 Builder/DI。当前组合根显式装配依赖，Builder 会把顺序和必需项隐藏起来。 |
| 创建型 | Factory Method 工厂方法 | 已有且合适。`adapter.For`、各包构造函数集中选择具体实现。 |
| 创建型 | Prototype 原型 | 不引入。热更采用不可变拓扑整体构建与原子替换，不需要通用对象克隆。 |
| 创建型 | Singleton 单例 | 避免新增。包级代理缓存正说明进程全局状态需要明确生命周期。 |
| 结构型 | Adapter 适配器 | 已有且是核心边界。`internal/adapter` 统一协议形态，`bridge` 承担异构协议转换。 |
| 结构型 | Bridge 桥接 | 已有且适合协议与实现分离。Anthropic/Gemini 桥接保留明确翻译边界。 |
| 结构型 | Composite 组合 | 已有。middleware 与插件按有序链组合；不再创建泛化步骤树。 |
| 结构型 | Decorator 装饰器 | 已有。`server.Middleware` 包裹 handler，适合横切职责。 |
| 结构型 | Facade 外观 | 现有 `Proxy`/服务 API 已形成包边界；无需再包一层只转调的 façade。 |
| 结构型 | Flyweight 享元 | 暂不引入。除 URL client 的显式共用外，没有测量证据说明大量细粒度对象是瓶颈。 |
| 结构型 | Proxy 代理 | 网关及渠道出站代理本身已具备代理职责；不要再用代理包装掩盖 client 所有权。 |
| 行为型 | Chain of Responsibility 责任链 | 已有。HTTP middleware、插件链和 failover 决策链职责明确。 |
| 行为型 | Command 命令 | 已有。运行时管理命令有独立类型、执行和审计流程。 |
| 行为型 | Interpreter 解释器 | 不引入。项目没有需要执行的配置表达式或策略 DSL。 |
| 行为型 | Iterator 迭代器 | 已有。`failover.Iterator` 封装优先级分组与权重起点。 |
| 行为型 | Mediator 中介者 | 不引入全局协调器。当前请求编排需要保留显式数据流和包边界。 |
| 行为型 | Memento 备忘录 | 不新增。热更回滚依赖旧不可变快照，不需要额外状态快照对象。 |
| 行为型 | Observer 观察者 | 已有轻量回调。健康事件通过 emit 接入告警；不再引入事件总线。 |
| 行为型 | State 状态 | 已有。key pool 冷却/禁用与 provider 健康状态是显式状态模型。 |
| 行为型 | Strategy 策略 | 已有且保持当前简化形态。keypool 用枚举和共享比较器；源码已指出每策略接口族会过度设计。 |
| 行为型 | Template Method 模板方法 | 不用继承层级模拟。Go 代码保持组合与显式函数调用。 |
| 行为型 | Visitor 访问者 | 不引入。没有稳定的异构对象树需要多套外部遍历操作。 |

模式矩阵是适用性检查，不是改造清单。现有模式以外的新增模式都需要独立的变化原因、边界和测试证据。

## Risks / Trade-offs

- [跨快照回归测试依赖并发时序] → 使用测试屏障或可注入 attempt hook，禁止靠 `Sleep` 竞态碰运气。
- [共享 attempt helper 隐藏 lane 差异] → helper 只覆盖释放、health/key 结果回写；各 lane 的过滤和响应出口仍显式实现，并用现有负面用例验证。
- [client 回收过早影响余额查询器] → 将启动余额绑定 URL 作为活跃引用保留；先覆盖引用生命周期，再启用删除/关闭逻辑。
- [同包文件拆分造成大范围无意义 diff] → 分域逐步移动，保持符号与行为不变；每组修改完成即跑质量门禁。
- [余额代理热重载语义不明确] → 本变更不重绑启动时余额查询器。若要让 SIGHUP 同步更新余额代理，先修改/补齐 `outbound-proxy` 规格并单独验证三面一致性。

## Migration Plan

1. 执行前复核 `HANDOFF.md`、`docs/ROADMAP.md` 和当前 phase plan；前序阶段闸门未通过时不开始代码任务。
2. 按 tasks 顺序逐项完成测试先行实现；每个任务结束运行其指定检查，并在最终任务运行 `make check`。
3. 不需要数据库迁移或配置迁移。内部重构出现问题时可按任务组回退；外部契约无须双写或兼容窗口。
4. 只有全量门禁通过后才更新任务验收记录；Git 写操作另需用户逐次明确授权。
