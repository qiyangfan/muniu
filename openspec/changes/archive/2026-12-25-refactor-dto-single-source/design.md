# Design

## Context

审查驱动（非新需求）。重复定义分布在协议层（4 份 chatToolCall、3 份心跳判定）、计量层（币种常量 8+ 处）、管理面（作用域字面量 9 处）；obskit 为四域共享叶子包但零测试。约束：protocol 是 DTO 单源（包依赖方向 adapter/proxy → protocol）、依赖白名单制、对外契约零变化、`make check` 是完成唯一标准。

## Goals / Non-Goals

**Goals:**
- 同一概念只有一个定义点：新方言/新币种/新作用域沿单源扩展，不改多处。
- 行为等价：全部既有测试原样通过，wire 形态有对拍测试钉住。
- 删除纯转发/无调用包装，降低误导面。

**Non-Goals:**
- 不动对外契约（API/schema/错误信封/配置格式）。
- 不引入设计模式包装（策略/工厂等无适用变化点，重复是数据定义级不是算法级）。
- 不抽前端 useResource（排除标准命中，理由见 tasks 6.2）。

## Decisions

1. **单源放 protocol 包而非各 adapter**：DTO 归属 protocol 的既有定位（包依赖方向契约），adapter 只是消费者；放 adapter 会造成 bridge→adapter 反向依赖。
2. **本包保留类型别名（`type chatToolCall = protocol.ChatToolCall`）**：调用点数十处不改名，缩小 diff 与回归面；别名零运行时成本。字段级收敛到信号消失即止，不做更深抽象。
3. **方言键表导出为 `CacheReadKeys` 可变切片**：读侧（cache_affinity 两层探测）与写侧（openai 平铺回落）消费同一键序，键序即回落优先序；deepseek quirk 写侧键 `prompt_cache_hit_tokens` 与读侧同表对拍（dto_test 钉三族代表键）。
4. **币种缺省值 `DefaultSettlement` + 取值域 `ValidCurrency` 分开导出**：报价币种与本位币值域同（CNY/USD）但语义不同，一个函数承载两个语义会误导；estimator 行级币种缺省同源。
5. **admin 作用域用方法 `Actor.IsGlobal()`**：字面量收敛到常量+方法，编译器挡拼写漂移；scope_matrix/scope 中间件测试不改（行为等价）。
6. **obskit 补测试不补功能**：覆盖率门禁 FAIL 的根因是纯函数无测试，不是包本身有问题；httptest 覆盖 FetchJSON 全分类，固定向量对拍签名原语。

## Risks / Trade-offs

- 类型别名掩盖真实定义位置：新会话 grep struct 字段可能找到旧别名处——已在新定义与别名处双向注释互指。
- json tag 逐字节漂移风险：dto_test 对 marshal 输出做逐字节断言，conformance fixture 与 adapter 流式测试兜底。
- 回滚：单 commit 纯代码重构，`git revert` 即回，无数据/配置迁移。
