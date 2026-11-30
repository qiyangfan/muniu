# 控制面客户端:身份 · 快照 · 注册 · 命令 · 上报(control-plane-client)

> 本文件描述 muniu 作为数据面消费锦官共享控制的**行为契约**。跨仓 wire schema 的
> 最终权威是锦官 X-01(`2026-11-26-add-control-contract-harness`)；2026-11-27 已按
> 锦官实际端点冻结（快照 RSA 头签名、camelCase 注册、命令数组、健康独立上报）。
> 字段变更必须双方 change 同步，禁止单边漂移。机器可校验副本见
> [contracts/control-plane-wire.v1.yaml](../../contracts/control-plane-wire.v1.yaml)。

## 1. 双形态与配置

- `control_plane.mode: standalone`(缺省):完全关闭控制面循环;价目/拓扑/租户走本地配置与管理面。
- `control_plane.mode: managed`:统一快照 + 注册心跳 + 命令 claim + 用量/健康上报。
- managed 必填:`base_url`、服务身份(`service_token` 或 `token_url/client_id/client_secret`)。
  快照验签默认按 `X-Jinguan-Key-Id` 从 `base_url + /.well-known/jwks.json` 取公钥
  (`snapshot_jwks_url` 可覆盖);`snapshot_public_key_file` 仅作离线 pin。pre-shared
  `service_token` **仅限 loopback**;非本机控制面必须用 Keycloak client credentials。
- 旧配置键(`control_plane.pricing_url/topology_url`、`auth.revocations_url`、
  `metering.ingest_url/ingest_token`、`metering.sink: ingest`)**已退役**,加载期拒绝。
- 控制面不可达不阻塞启动与数据面;控制面配置缺失/非法属于启动期错误。

```yaml
control_plane:
  mode: managed
  base_url: "https://jinguan.example.com"
  token_url: "https://keycloak.example.com/realms/longzhong/protocol/openid-connect/token"
  client_id: "muniu-control"
  client_secret: "${MUNIU_CONTROL_CLIENT_SECRET}"
  snapshot_jwks_url: "https://jinguan.example.com/.well-known/jwks.json"
  poll_interval_sec: 60
  heartbeat_interval_sec: 30
  command_poll_interval_sec: 15
  request_timeout_sec: 10
service_api:
  token: "${MUNIU_SERVICE_READ_TOKEN}"          # 本地回环演练
  issuer: "https://keycloak.example.com/realms/longzhong"
  clients: ["jinguan-read-muniu"]
  # audience: muniu                           # 缺省
  # required_scope: service:read               # 缺省
```

## 2. 服务身份

- 出站:所有控制面请求带 `Authorization: Bearer <service token>`。
  - client credentials 短时 token,缓存至到期前 30s;请求
    `control:register control:snapshot control:command control:usage` 四个 scope;
  - pre-shared 仅本地演练,配置校验拒绝非 loopback base_url。
- 入站服务只读 API:本地 `service_api.token` 恒时比较且只接受回环来源;声明
  `service_api.issuer` 后校验 Keycloak RS256 服务 token(discovery/JWKS 按 kid 缓存、
  未知 kid 限速刷新),要求 `aud` 含 `muniu`、`azp` 命中 `clients` 白名单、`scope`
  含 `service:read`、`iss/exp/nbf` 有效。未配置任何身份即不挂载。
- 凭据只存内存,日志/payload 不回显;注册 payload 不含 endpoint、凭据或服务域配置。

## 3. 统一快照

- 端点:`GET /control/v1/snapshot`,带 `If-None-Match` 条件请求;304 视为可达。
- 响应头:`ETag`、`X-Jinguan-Signature`(RSA-SHA256 PKCS#1 v1.5,对**原始响应体**签名)、
  `X-Jinguan-Key-Id`。JWKS 公钥按 kid 缓存;未知 kid 限速强制刷新,退役/轮换公钥同时发布。
  旧 `X-Control-Signature` 仅用于升级期读取 last-known。
- 响应体:

```json
{
  "version": 1,
  "observed_at": "2026-11-27T00:00:00Z",
  "payload": {
    "pricing": [{"alias":"m","currency":"CNY","input":"2.00","cached_input":"","vision_input":"","output":"8.00","timezone":"UTC","time_windows":[]}],
    "image_pricing": [{"alias":"img-a","currency":"CNY","default":"0.50","tiers":{"1024x1024|standard":"1.00"}}],
    "topology": {"providers":[],"model_routes":{},"models":[]},
    "revocations": {"version":1,"revoked":[]},
    "tenants": [{"id":"...","name":"default","status":"active","rpm_limit":0,"tpm_limit":0,"daily_quota_credits":0}],
    "policies": null
  }
}
```

- 版本单调:低于当前版本的响应拒绝;`pricing`/`topology` 缺席表示保留现状,`[]`/空对象表示显式清空。
  吊销名单版本同样单调:低于已应用版本即整包拒绝,防止回退快照落 last-known 后在重启时复活已吊销 key。
- `image_pricing` 同样按「缺席保留、`[]` 清空、非空整表替换」处理;金额与档位逐条解析并换算本位币,
  任一条非法整包拒绝,不做部分应用。
- 应用顺序:先构建价目表/候选拓扑/租户配额,再单事务落库(价目整表替换、租户 upsert 且缺席停用、
  last-known + 审计),最后切换内存目录;任何一步失败保留旧目录。
- 租户身份以控制面 ID 为准:managed 本地租户表只是投影。同名不同 ID 的本地残留无引用
  (`api_keys`/`semantic_cache`/管理员租户绑定均为零)时随快照事务删除;有引用则整包拒绝并报
  `tenant_identity_conflict`,需人工迁移,禁止静默改写历史归属。
- 租户并发上限从 `entitlements.quotas` 的 `max_inflight` 维度读取(0=不限);维度缺席时回落本地
  `tenant_default_max_inflight`/`tenant_max_inflight`,快照整体替换时缺席租户的 managed 覆盖同步撤销。
- 安全类 fail-closed:`revocations` 或 `tenants` 缺失、签名无效、JSON 非法 → 整包拒绝。
  managed 下未收到有效吊销快照前平台 key 一律拒绝;租户配额快照未就绪时数据面 503;
  租户 `status=disabled` 时数据面 403 `tenant_disabled`(命中快照即时生效,含平台 key)。
- 非安全类 last-known:控制面缺席时用本地 last-known 起服,状态标 `stale`,数据面继续。
- `policies` 只做投影与计数,不进入转发热路径。

## 4. 注册与心跳

- `POST /control/v1/registry/register`(幂等注册)与
  `POST /control/v1/registry/heartbeat`。
- payload:`serviceId=muniu`、`instanceId`、`environment`、`version`、`capabilities`、
  `adminCapabilities`;心跳只带 `serviceId/instanceId`。健康状态独立 `POST /ingest/health`
  (`serviceId/instanceId/status/observedAt`),失败不伪造 ready。
- 失败指数退避(1s→60s),恢复后重新注册并补报;不阻塞数据面。
- 不伪造 ready:健康只由 DB ping/资源探针给出,未知时 `unknown`。
- 状态迁移(ok↔degraded)写系统审计;逐心跳不写库,只留结构化日志。

## 5. 用量与健康

- `metering.sink: control`(managed 缺省):先写本地 `usage_logs`,再以服务身份
  `POST /ingest/usage` `{"source":"muniu","schema_version":1,"rows":[UsageRow...]}`。
  服务身份由控制面客户端统一注入 `Authorization` 与 `X-Service-Id`(local 回环
  pre-shared;managed 为 Keycloak `control:usage`);锦官要求 `source` 等于认证服务。
- 推送失败返回错误 → 计量管道整批落 `metering_buffer`,恢复后按序续传;行主键幂等。
- LLM **计费行**只由 muniu 产生并上报；直连生产方的 LLM 非计费观测事件由该生产方
  经锦官 `/ingest/events` 上报，不进入 `usage_records`，muniu 不转发、不代报；
  健康事件独立于计费行。

## 6. 跨服务命令

- `POST /control/v1/commands/claim` 拉取(请求只带 `limit`，响应为 command-envelope 数组);
  `POST /control/v1/commands/{id}/ack` 回执 `SUCCEEDED|FAILED`（result 对象或 error 文本）。
- 有限动作枚举:`cache_purge`(参数 `all=true` 或 `tenant`,二选一)、`topology_reload`(仅 standalone,空参数)。
- 未知 action/schema_version/参数 → `failed` 回执且不执行;命令 ID 幂等,已终态不重复执行;
  claim 后先在本地台账落 `pending` 再执行,终态更新失败不回执、等重投;ack 失败重试上限 5 次。
- 本地运行命令由内嵌控制台直接调用同一执行器,不经队列;锦官不可用仍可执行。
- 执行结果写 `control_commands` 台账,跨服务命令另写系统审计。

## 7. 只读投影与管理面边界

- `GET /service/v1/read-projection`(服务身份):返回 `service_id/version/etag/observed_at/sections`
  信封，供锦官只读投影；`GET /service/v1/summary` 保留为兼容摘要。字段脱敏，不含凭据、
  token、连接串或服务域配置原值。
- managed 下本地价目/租户/拓扑写入口 403;`SIGHUP` 拓扑重载被忽略。
- key 签发仍在本地，但 managed 下必须先获得有效快照/last-known（否则 503
  `tenant_directory_unavailable`），且绑定租户必须命中快照租户目录并为 `active`。
- 运行时页:`GET/POST /admin/v1/runtime/commands`、`GET /admin/v1/runtime/{status,shared-control,logs}`;
  GLOBAL 主体可访问,GET 不写审计,命令写操作走统一审计。

## 8. 失败矩阵(摘要)

| 缺失/故障 | 数据面 | 控制能力 |
| --- | --- | --- |
| 锦官不可达 | last-known 继续;无 last-known 时租户配额 fail-closed(503) | 注册/心跳/命令退避重试 |
| 快照签名/结构非法 | 保留旧目录 | 记录 last_error,不推进版本 |
| 吊销快照缺失(managed) | 平台 key 拒绝;本地查库 key 可用 | — |
| 服务身份失效 | 数据面不受影响 | 控制面调用 401/403,沿用 last-known |
| 本地命令(锦官不可用) | 正常 | 内嵌控制台直接执行并审计 |
