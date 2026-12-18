# upstream-quota-observation Specification

## Purpose

上游套餐/账号额度观测:把订阅套餐(5h/周窗口)与逐 key 余额之外的额度事实——窗口利用率与重置时刻——纳为池成员档案。拥有额度数据从哪来(被动头捕获 + 主动查询器,逐家证据门控)、放哪(持久化与新鲜度)、怎么看(管理面只读总览)的全部需求;调度如何消费归 keypool-scheduling。

## Requirements

### Requirement: quota 源声明值域与配对校验

`providers[].quota.kind` 值域必须 (MUST) 为 `none`(缺省)|`claude-oauth`|`glm-plan`|`minimax-plan`|`mimo-plan`|`opencode-go`|`volc-ark`,非法取值加载期拒绝,报错文案与值域清单同源渲染;配对约束:`claude-oauth` 仅 `auth: oauth` 的 anthropic 渠道可声明,`glm-plan`/`minimax-plan`/`mimo-plan`/`opencode-go` 仅 bearer 计费渠道可声明,`volc-ark` 为账户级源(每渠道单条,不逐 key);YAML 加载与控制面拓扑守门必须 (MUST) 消费同一套共享校验函数,不得只在文件源生效。未声明 `quota:` 的渠道零行为(零请求/零落库/零捕获)。

#### Scenario: 非法 kind 加载期拒绝

- **WHEN** 配置声明 `quota: kind: codex`(不在值域)
- **THEN** 加载失败,报错文案列出全部合法值

#### Scenario: 配对错误拒绝

- **WHEN** `auth: bearer` 的 anthropic 渠道声明 `quota: kind: claude-oauth`
- **THEN** 加载失败(控制面拓扑同载荷同判),报错指明 claude-oauth 须声明在 oauth 渠道

#### Scenario: 控制面拓扑同源校验

- **WHEN** 控制面拓扑热替换载荷声明非法 quota kind 或错误配对
- **THEN** 快照替换被拒绝、旧快照保留,判定与 YAML 加载同一套共享校验

### Requirement: 被动头捕获(claude-oauth)

声明 `claude-oauth` 的渠道,其出站推理响应上的 `anthropic-ratelimit-unified-*` 头(5h/7d 利用率与重置时刻)必须 (MUST) 被捕获为该账号成员的窗口档案更新(利用率换算剩余百分比);捕获必须 (MUST) 零额外上游请求、零响应转发字节改动;头缺失或解析失败必须 (MUST) 零副作用——不冷却、不禁用、不覆盖既有档案;捕获的观测不得 (MUST NOT) 参与错误分类。

#### Scenario: 成功响应头入档

- **WHEN** oauth 渠道一次推理成功响应携带 unified 5h/7d 利用率与重置头
- **THEN** 该账号窗口档案更新(剩余百分比/重置时刻/观测时刻/来源=passive),响应字节零变化

#### Scenario: 头缺失零副作用

- **WHEN** 同渠道某响应未携带 unified 头(如上游网关剥离)
- **THEN** 档案保持原值,无冷却、无禁用、无落库覆写

### Requirement: 主动查询器(逐 key 套餐源)

`glm-plan`/`minimax-plan`/`mimo-plan`/`opencode-go` 必须 (MUST) 以渠道成员自身凭据逐 key 查询各自套餐用量端点(智谱 `{host}/api/monitor/usage/quota/limit`、MiniMax `/v1/token_plan/remains`、MiMo `v1/platform/token_plan`、OpenCode `inference/go/v1/usage`),认证形态必须 (MUST) 与各家实证一致(GLM 为裸 Authorization 值不带 Bearer 前缀,其余为 Bearer);成功响应写入该成员窗口档案(剩余百分比与重置时刻),百分比与重置时刻至少其一可解析才构成有效观测;查询失败按既有余额源纪律留痕并递增失败计数,必须 (MUST) 不驱动任何冷却迁移;端点形态与字段以官方文档/官方插件源码为据并经本仓 conformance fixture 钉住,未实证字段不得 (MUST NOT) 臆测解析。

#### Scenario: 逐 key 查询入档

- **WHEN** glm-plan 渠道的两把 key 各完成一次成功查询,利用率与重置时刻不同
- **THEN** 两成员档案各自更新,互不串档

#### Scenario: 查询失败不冷却

- **WHEN** 某 key 的套餐查询超时失败
- **THEN** 该 key 失败计数留痕递增,池内冷却状态零变化,调度不受影响

#### Scenario: 认证形态逐家一致

- **WHEN** glm-plan 与 minimax-plan 渠道各发起一次套餐查询
- **THEN** GLM 请求 Authorization 头为裸凭据值,MiniMax 请求为 `Bearer <凭据>`,与各自官方实证一致

### Requirement: MiniMax Token Plan 解析与旧端点兼容

`minimax-plan` 必须 (MUST) 首先查询区域域名的 `/v1/token_plan/remains`;网络、HTTP 或响应形态失败时最多回退一次到官方文档的 `/backend/account/token_plan/remains_percent`。两种响应均须 (MUST) 归一为 general 的 5h/weekly 窗口;status 1/2 有效、3 无额度、未知 status 忽略。`base_resp` 可缺省,但非零 `status_code` 必须 (MUST) 拒绝。

#### Scenario: 按配置区域查询当前 Token Plan

- **WHEN** MiniMax provider 配置了 `api.minimaxi.com`、`api.minimax.cn` 或 `api.minimax.io`
- **THEN** 首先在同一 host 查询 `/v1/token_plan/remains`,使用 Bearer Subscription Key

#### Scenario: 兼容旧 Token Plan 响应字段

- **WHEN** 当前端点返回数值 `*_remaining_percent`,或回退端点返回带 `%` 的 `*_used_percent`
- **THEN** 前者直接作为剩余度;后者以 `100 − 已用百分比` 换算。两者都按毫秒 `end_time`/`weekly_end_time` 归一

#### Scenario: general 桶与已知状态

- **WHEN** 响应包含 general 与其它模型桶,窗口 status 为 1/2/3 或未知值
- **THEN** 只纳入 general 的 status 1/2 窗口;其它桶及 status 3/未知窗口不入档

#### Scenario: 业务状态缺失但窗口有效

- **WHEN** 响应缺少 `base_resp`,但 general 行有可解析的 status 与窗口百分比
- **THEN** 仍归一有效窗口;空响应或不可解析窗口仍报错零窗口

#### Scenario: 非零业务错误不回退

- **WHEN** 任一端点返回非零 `base_resp.status_code`
- **THEN** 查询失败且不生成额度窗口,不再请求兼容端点

### Requirement: MiMo 钱包余额端点不并入

MiMo 现金/赠金/信控余额端点(`v1/platform/balance`)必须 (MUST NOT) 由本能力的 quota 源查询或落窗口档案——余额观测归既有 provider-balance-alerting 值域,其 API-key 形态落地为该值域新 kind 时零涉本仓窗口档案。

#### Scenario: mimo-plan 渠道零余额请求

- **WHEN** 渠道声明 `quota: kind: mimo-plan`
- **THEN** 网关仅查询 `v1/platform/token_plan`,不产生任何 `v1/platform/balance` 请求或落库

### Requirement: 账户级源不回写池(volc-ark)

`volc-ark` 必须 (MUST) 每渠道单次 Access-Key 签名查询(官方 `GetAFPUsage`:5 小时/日/周/月四滚动窗口 Quota/Used/ResetTime),观测落账户哨兵行(与 aliyun-bss/volc-bss 余额源同纪律),必须 (MUST) 不回写任何池成员、不参与逐成员调度排序;仅管理面可见并接既有告警链。响应聚合出窗口剩余百分比与重置时刻,单位换算(AFP)不进本仓口径——百分比即全量口径。

#### Scenario: 账户级观测零池副作用

- **WHEN** volc-ark 源完成一次成功查询
- **THEN** 总览可见四窗口剩余与重置时刻,池成员档案与调度零变化

#### Scenario: 模型分摊窗口不进通用择号

- **WHEN** 渠道额度按模型系数分摊(如火山 AFP 按模型扣减),池策略与证据冷却仍只消费全账号共享窗口
- **THEN** 模型分摊明细仅在总览展示,择号行为不因请求模型变化而切换判据

### Requirement: 窗口档案持久化与新鲜度

窗口观测必须 (MUST) 按渠道/额度源 kind/成员/窗口种类/剩余百分比/重置时刻/观测时刻/来源落库并在启动时加载恢复;同一次观测仅更新实际返回且可解析的窗口,未返回窗口必须 (MUST) 保留原观测时刻(不得刷新其新鲜期),直至自然陈旧或源切换清理;当前配置的额度源 kind 必须 (MUST) 与加载档案的 kind 一致,不同 kind 的旧档案不得 (MUST NOT) 驱动调度;超过新鲜期(与该源查询节奏同源)的档案必须 (MUST) 标记陈旧,陈旧档案不得 (MUST NOT) 驱动调度排序与冷却证据(视同无档案);SIGHUP/控制面热替换必须 (MUST) 保留仍在配置成员且额度源 kind 未变化的档案行,孤儿成员与旧 kind 档案对账清理。

#### Scenario: 重启恢复窗口档案

- **WHEN** 某账号 5h 窗口重置时刻在明天,网关重启
- **THEN** 启动加载后该档案仍可被冷却证据与 remaining 排序消费

#### Scenario: 陈旧档案回落

- **WHEN** 某成员档案观测时刻超出新鲜期且此后无流量(被动源)
- **THEN** 排序视同无档案(回落配置权重),冷却证据不采用

#### Scenario: 热替换对账孤儿行

- **WHEN** 拓扑热替换移除某 key 且该 key 的档案行仍在
- **THEN** 档案行被清除;仍在配置的成员档案无损

#### Scenario: 部分窗口响应保留未返回窗口的旧观测时刻

- **WHEN** 某成员此前有 5h 与 weekly 两窗口,新一次成功响应仅返回可解析的 5h 窗口
- **THEN** 5h 行更新;weekly 行保留原 observed_at,按其原新鲜期自然陈旧,不得因部分响应刷新 weekly 的新鲜期

#### Scenario: 额度源切换隔离旧档案

- **WHEN** 同 provider/member 从 glm-plan 热替换为 minimax-plan,且旧 kind 档案行尚未过新鲜期
- **THEN** 池只加载 minimax-plan 档案;glm-plan 行对新策略不可见并由拓扑对账清理

#### Scenario: 被动捕获档案重启恢复

- **WHEN** claude-oauth 成功响应头捕获 5h/7d 窗口后网关重启
- **THEN** 两窗口档案从 member_quotas 恢复,后续 429 可使用 reset_at 证据

### Requirement: 管理面只读额度总览

管理面必须 (MUST) 提供额度总览端点(渠道→成员→窗口:种类/剩余百分比/重置时刻/观测时刻/来源/陈旧态),接入既有管理鉴权与审计面,不得 (MUST NOT) 绕过 admin 中间件;端点契约必须 (MUST) 与 OpenAPI/api-types 同步(漂移门禁)。

#### Scenario: 未鉴权拒绝

- **WHEN** 未携带管理凭据请求额度总览端点
- **THEN** 与其他 admin 端点同语义拒绝

#### Scenario: 契约无漂移

- **WHEN** 端点响应形态与 OpenAPI 契约比对
- **THEN** 双向比对测试通过(既有漂移门禁扩展)

### Requirement: 管理员只读额度总览

控制台 MUST 仅向 GLOBAL 管理员提供套餐额度页面，并通过 `GET /admin/v1/quotas` 读取已保存的总览。页面 MUST NOT 直接访问额度上游或修改额度配置；重新读取页面数据 MUST NOT 触发上游额度查询。

#### Scenario: 全局管理员打开额度页面

- **WHEN** GLOBAL 管理员打开套餐额度页面
- **THEN** 控制台读取额度总览，并提供只读数据

#### Scenario: 租户管理员无法进入额度页面

- **WHEN** TENANT 管理员查看控制台导航或尝试访问额度总览接口
- **THEN** 导航不显示套餐额度入口，接口仍按管理面权限拒绝请求

#### Scenario: 重新读取已保存的额度数据

- **WHEN** 管理员请求重新读取页面数据
- **THEN** 控制台再次读取管理面总览，不触发任何额度上游查询

### Requirement: 展示渠道成员窗口数据

额度页面 MUST 按渠道分组，并将每个窗口关联至所属成员。页面 MUST 展示渠道名、额度源类型、成员标识、窗口种类、剩余百分比、可用的重置时刻、观测时刻、采集方式和服务端陈旧状态；剩余百分比 MUST 按“剩余”含义展示，且 MUST NOT 反转、重算或截断接口返回值。

页面 MUST 将已知额度源类型、窗口种类和采集方式映射为中文。遇到未登记值时 MUST 原样显示接口值，不得隐藏记录或令页面报错。成员标识 `__account__` MUST 显示为“账户级”。

页面 MUST 使用 `formatDateTime` 格式化重置与观测时刻；`reset_at` 缺省时 MUST 明确显示“不可用”。

#### Scenario: 展示多个渠道与成员窗口

- **WHEN** 总览返回多个渠道、成员及窗口
- **THEN** 每个窗口都能关联到所属渠道与成员，并显示剩余百分比、观测时刻、来源和陈旧状态

#### Scenario: 展示账户级观测

- **WHEN** 成员标识为账户级哨兵值 `__account__`
- **THEN** 页面将该成员显示为“账户级”，而不是把内部哨兵值作为用户标签

#### Scenario: 窗口没有重置时刻

- **WHEN** 窗口没有 `reset_at`
- **THEN** 页面明确显示重置时刻不可用，不显示空白或无效日期

#### Scenario: 遇到未知来源或窗口种类

- **WHEN** 总览包含控制台尚无中文映射的来源或窗口种类
- **THEN** 页面保留并显示接口返回的原值，不隐藏该窗口或令页面报错

### Requirement: 如实区分额度数据状态

页面 MUST 使用接口返回的 `stale` 标志表达陈旧状态，不得在前端另算陈旧口径；页面 MUST 区分未配置来源、来源已配置但尚无观测、读取失败和已有观测。

#### Scenario: 显示陈旧观测

- **WHEN** 某额度窗口的 `stale` 为 true
- **THEN** 页面明确标为陈旧，同时保留剩余百分比和可用时间信息

#### Scenario: 已配置来源尚无观测

- **WHEN** 渠道出现在总览中但没有成员观测
- **THEN** 页面提示尚无观测，不将其误报为查询失败或额度为零

#### Scenario: 尚无已配置额度来源

- **WHEN** 总览的 `providers` 为空
- **THEN** 页面提示尚未声明额度来源，不创建虚构渠道或窗口

#### Scenario: 总览请求失败

- **WHEN** 管理面总览读取失败
- **THEN** 首次读取显示可见错误和重试入口，不以空白内容代替错误

#### Scenario: 重新读取失败

- **WHEN** 页面已显示成功读取的额度快照，随后重新读取失败
- **THEN** 页面保留最近一次成功快照并显示可见错误和重试入口

#### Scenario: 零剩余观测

- **WHEN** 某窗口的 `remaining_percent` 为 0 且 `stale` 为 false
- **THEN** 页面显示 `0% 剩余` 与有效状态，不将其误报为陈旧或读取失败

### Requirement: 额度信息适配控制台屏幕与主题

额度页面 MUST 在 375、768 和 1280 像素视口及亮色、暗色主题下保持字段可读；窄屏 MUST 以逐条卡片呈现窗口信息，较宽屏 MUST 提供可逐行核对的列表。桌面和移动导航 MUST 保持全部适用页签可达，且 MUST NOT 因新增页签而挤压、换行或裁切导航标签。

#### Scenario: 窄屏查看额度窗口

- **WHEN** 管理员在 375 像素宽视口查看额度总览
- **THEN** 每条窗口的渠道、成员、剩余度、观测状态和来源均可读取，操作入口不遮挡数据

#### Scenario: 中大屏与暗色主题查看额度窗口

- **WHEN** 管理员在 768 或 1280 像素视口切换亮色或暗色主题
- **THEN** 列表字段不被裁切，陈旧状态和错误提示仍可辨认，页面不出现主题专属的不可读颜色

#### Scenario: 十个全局页签窄屏导航

- **WHEN** GLOBAL 管理员在 375 像素宽视口查看主导航
- **THEN** 导航项保持可读且不换成多行，所有十个全局入口都可通过横向滚动和键盘焦点到达
