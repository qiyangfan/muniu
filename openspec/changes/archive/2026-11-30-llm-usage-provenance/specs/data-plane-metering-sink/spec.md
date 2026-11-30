# Spec Delta

## MODIFIED Requirements

### Requirement: 控制面用量与健康上报

muniu SHALL 以服务身份向锦官推送 LLM **计费行**与 health 事件，带 source=muniu、
租户/key/模型维度与幂等键；LLM **计费行** SHALL 以 muniu 为唯一来源；直连生产方的
LLM 非计费观测事件 SHALL NOT 由 muniu 转发或代报，也不进入计费行；锦官不可用 SHALL
本地缓冲并重试；SHALL NOT 上报请求内容或凭据。

#### Scenario: 用量上报

- WHEN 请求完成计量
- THEN 计费行事件发送

#### Scenario: 断网缓冲

- GIVEN 锦官不可用
- WHEN 产生计费行
- THEN 本地缓冲，恢复补发

#### Scenario: 服务认证

- WHEN 无服务身份上报
- THEN 401/403，不落库

#### Scenario: 直连观测事件不由 muniu 代报

- GIVEN 生产方直连 LLM，调用不经过 muniu
- WHEN 该调用产生非计费用量
- THEN 该生产方自行经锦官 /ingest/events 上报
- AND muniu 不生成计费行、不转发或代报该事件
