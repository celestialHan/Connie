# 按改动范围阅读设计

- 现行。[架构与存储](architecture.md)说明组件职责和两端存储。依据见[仓库说明](../../README.md)与[服务端观察说明](../../server/OBSERVER.md)。迁移与运行待核。
- 现行。[决策约束](decisions.md)说明幂等、未知执行、取消和来源隔离。依据见 [F1 协议](../../CONTRACT-NOTES.md)与[服务端观察说明](../../server/OBSERVER.md)。运行行为待核。
- 历史。[按段落使用 F1 材料](decisions.md#按段落使用-f1-材料)标出草稿启动和验证措辞。依据见 [F1 模拟传输](../../TRANSPORT.md)与 [F1 协议](../../CONTRACT-NOTES.md)。契约与实现的逐项对齐待核。
- 现行。[观察页设计](../DESIGN.md)说明入口、来源状态和交互。依据见[页面说明](../../web/README.md)与[服务端观察说明](../../server/OBSERVER.md)。生产运行待核。
- 现行。[产品目标与现状](../PRODUCT_SENSE.md)说明授权至结果写回的设计。模拟路径和生产断点以[仓库说明](../../README.md)为据。
- 现行。[开发规则](../DEVELOPMENT.md)说明评审和同步。阅读入口见[任务入口](../../AGENTS.md)，脚本以 [package.json](../../package.json) 为据。
- 已归档。[文档实施计划](../exec-plans/completed/context-system-20261124.md)记录实施范围、基线和独立静态验收结果。
- 现行。[技术债记录](../exec-plans/tech-debt-tracker.md)记录欠项和复核时机。来源见[仓库说明](../../README.md)、[仓库脚本](../../package.json)和上列 F1 材料。

- 现行。[质量规范](../testing/README.md)和[组件接口用例](../testing/interface-cases/cases.md)记录检查要求、接口断言和证据边界。依据见[仓库脚本](../../package.json)、[Go 模块](../../go.mod)、[开发规则](../DEVELOPMENT.md)及用例所引的测试。执行待核，本轮未执行。

文档新增、移动、职责或状态变化时，维护者更新本页。
