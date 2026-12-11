# quota 源响应 fixture(ADR-0029)

各家套餐额度查询端点响应形态钉子;解析器测试逐文件消费。证据按“端点响应解析”与“路由/错误旁证”区分:

- `glm-plan/quota_limit.json` — 用户 GLM Coding Plan 真机响应(2026-12-11,脱敏:套餐等级及 `usageDetails` 内容省略),请求
  `GET {open.bigmodel.cn|api.z.ai}/api/monitor/usage/quota/limit`,裸 Authorization 值。
  CC Switch [`coding_plan.rs`](https://github.com/farion1231/cc-switch/blob/deb12b5c61ff2117f97dd0325ebcefa824063240/src-tauri/src/services/coding_plan.rs)
  交叉印证 `TOKENS_LIMIT unit=3` 为 5h、`unit=6` 为 weekly;`nextResetTime` 为毫秒。
  `TIME_LIMIT` 是 MCP 工具额度:Magpie 将其与模型额度分开,因此 fixture 保留展示,但不进入模型选号或 429 冷却证据。
  官方 GLM usage 插件仍只映射 5h 与 MCP 月窗;未知显式 `unit` 跳过,不臆测归类。
- `minimax-plan/token_plan_remains.json` — 当前 Token Plan 主路径 `/v1/token_plan/remains` 的文档/开源实现交叉样本:
  [Magpie `planquota.go`](https://github.com/yetone/magpie/blob/031dc0e084f0cd2abe3313c13bf26fafdbf357f2/internal/provider/planquota.go)
  与 [coding-quota-bar API 核对](https://github.com/hyizhou/coding-quota-bar/blob/main/api-docs/minimax/MINIMAX_API.md) 均使用该路径和数值 `*_remaining_percent`;[dsh-connect-minimaxcode changelog](https://github.com/JeffTsuiCUG/dsh-connect-minimaxcode/blob/main/README.en.md)
  0.5.7(2026-11-10) 记录 MiniMax Code 旧 `/backend/account/token_plan/remains_percent` 对账号返回空 shape 后切换到此路径,
  0.6.6 记录 2026-11-12 上游把百分比从已用字符串变为剩余数值,0.6.7 同时兼容两种字段口径。
  新路径仍未公开完整 schema,此 fixture 为公开响应示例归一,不是本项目真机样本。
- `minimax-plan/remains_percent.json` — MiniMax 官方 Token Plan FAQ/M Plan Usage 文档端点
  `GET https://api.minimax.cn|api.minimax.io/backend/account/token_plan/remains_percent` 的兼容 fixture;
  文档形态为已用百分比字符串。MiniMax Code 客户端记录该路径仍作为回退,所以本实现仅在新路径网络/HTTP/shape 失败时调用。
  CC Switch 的 `/v1/api/openplatform/coding_plan/remains` 是另一个旧 Coding Plan API,不与 Token Plan 两个路径混用。
- `mimo-plan/token_plan.json` — 官方 [MiMo Token Plan 文档](https://mimo.mi.com/docs/en-US/api/asset/credits-get)
  的响应形态(`/v1/platform/token_plan`,Bearer 专属 key);`period.end_at` 为 UTC `YYYY-MM-DD HH:mm:ss`,
  `quota` 提供 credits 余量。Magpie 与 CC Switch 都解析周期结束时刻;fixture 为文档样本,非真机响应。
- `opencode-go/usage.json` — 官方文档(opencode.ai/docs/console/go,
  `inference/go/v1/usage`,Bearer;percent 已用口径,resetsAt ISO8601)。Magpie 与 CC Switch 的解析器
  说明 0% 用量时 `resetsAt` 是空窗占位值,不当作真实重置证据;官方文档未说明该边界,当前按两实现交叉结论处理。
- `volc-ark/get_afp_usage.json` — 官方 GetAFPUsage 文档(`docs.volcengine.com/docs/ark/get-afp-usage-api`):
  Access-Key HMAC-SHA256,Quota/Used 字符串,ResetTime 毫秒。当前只接官方文档化 Agent Plan AFP 四窗口;
  Magpie/CC Switch 对 Coding Plan 私有接口的支持不作为本端点字段依据。
- `router-for-me/CLIProxyAPI` 在所查 revision `8aaf875` 未发现上述 API-key 套餐查询器;
  discussion #4136 是功能提案,不作为解析字段证据。

Claude OAuth `anthropic-ratelimit-unified-*` 为逆向形态。Magpie 根据 Claude Code 的 rate-limit event 合成同名响应头,
可佐证窗口值形态,但不能证明所有 OAuth 上游响应都会携带这些头;本项目仍需真机 OAuth 捕获样本。
