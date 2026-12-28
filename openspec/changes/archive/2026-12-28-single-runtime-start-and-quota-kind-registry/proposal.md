# Proposal

## Why

额度源分类分散在配置、quota、keypool 和装配代码中，新增来源容易漏改一处；控制面 Runtime 重复或并发启动会重复拉起后台循环。统一分类描述并明确 Runtime 的一次性生命周期，降低后续接入和关闭时的失配风险。

## What Changes

- 将额度源配置值、采集类别和 Claude 订阅冷却标记收敛到同一份内部定义，保持现有额度采集行为和值域不变。
- 让 Runtime 的并发或重复 Start 不重复启动循环，Close 后不再允许启动；Close 保持幂等。

## Capabilities

### New Capabilities

无。

### Modified Capabilities

- `control-snapshot-consumer`: 明确控制面后台 Runtime 的单次启动与关闭后不可重启语义。

## Impact

涉及 `internal/quotakind`、`internal/config`、`internal/quota`、`internal/keypool`、`internal/control` 和 `cmd/muniu`；不新增依赖或持久化格式。额度源已有对外契约不变，只有 Runtime 重复启动行为被收敛为幂等。
