# Tasks

## 1. 额度源元数据收敛

- [x] 1.1 建立额度源定义并让配置校验、quota、keypool 和进程装配共用它；用 kind 值域、分类、未知来源和各装配类别测试验证。

## 2. 控制面 Runtime 生命周期

- [x] 2.1 让并发/重复启动至多启动一组后台循环，关闭后阻止重启；用并发 Start、重复 Close 和关闭后 Start 回归测试验证。

## 3. 全量验收

- [x] 3.1 运行 `make check`；Go race、覆盖率、Web、Rust 与 OpenSpec 检查全通过，覆盖率 76.6%。
