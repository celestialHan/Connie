# 从任务入口找到仓库依据

每项任务开始时主动读取本页。不要假定工具会自动加载它。

## 先读产品、开发规则和工作记录

1. [产品目标与现状](docs/PRODUCT_SENSE.md)
2. [开发规则](docs/DEVELOPMENT.md)
3. [文档实施计划](docs/exec-plans/completed/context-system-20261124.md)
4. [技术债记录](docs/exec-plans/tech-debt-tracker.md)

## 按改动目录补读依据

| 改动范围 | 阅读入口 |
| --- | --- |
| `server/` 或 `local/` | [架构](docs/design-docs/architecture.md)、[存储](docs/design-docs/storage.md)、[协议](docs/design-docs/protocol.md)、[恢复](docs/design-docs/recovery.md)、[日志](docs/design-docs/logging.md)、[决策约束](docs/design-docs/decisions.md)、[Router 与本地协同基线](docs/design-docs/router-local-collab.md) |
| `web/` | [观察页设计](docs/DESIGN.md)、[页面说明](web/README.md)、[服务端观察说明](server/OBSERVER.md) |
| 契约 | [决策约束](docs/design-docs/decisions.md)、[F1 模拟传输](TRANSPORT.md)、[F1 协议](CONTRACT-NOTES.md)，按范围读 [任务信封模式](contracts/v1.schema.json) 或 [观察契约](contracts/observer-v1.md)及[响应模式](contracts/observer-v1.schema.json) |

接口、测试或质量规则变更时，先读[质量规范](docs/testing/README.md)和[组件接口用例](docs/testing/interface-cases/cases.md)。

提交评审前按[变更同步表](docs/DEVELOPMENT.md#按变更同步文档)核对写回位置。其他设计入口见[设计索引](docs/design-docs/index.md)。

## 以任务授权约束操作

当前入口基于[仓库说明](README.md)和[实施计划](docs/exec-plans/completed/context-system-20261124.md)。阅读和同步顺序是本次文档设计。文档独立静态复核已通过，计划已归档。测试、Git 写入和合并仍须另行授权。

本次授权限于计划列出的文档。保持业务源码、界面、测试和平台配置原样。使用只读 Git 检查。运行测试、监听、启动模型、暂存、提交、推送和合并均需另行授权。

入口、目录职责或授权范围变化时，维护者更新本页。
