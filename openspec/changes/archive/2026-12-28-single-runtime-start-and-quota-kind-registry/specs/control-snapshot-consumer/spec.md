# Spec Delta

## ADDED Requirements

### Requirement: 控制面后台循环生命周期
控制面消费者的后台循环生命周期 SHALL 为单次。并发或重复启动 MUST NOT 创建多组循环；关闭 MUST 可重复调用；关闭开始后 MUST NOT 再次启动后台循环。

#### Scenario: 重复或并发启动
- **WHEN** 控制面消费者收到并发或重复启动请求
- **THEN** 最多启动一组后台循环

#### Scenario: 关闭后启动
- **GIVEN** 控制面消费者已开始关闭
- **WHEN** 再次调用关闭或请求启动
- **THEN** 重复关闭安全返回，后台循环不得重新启动
