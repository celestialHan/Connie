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
| 契约 | [决策约束](docs/design-docs/decisions.md)、[F1 模拟传输](docs/design-docs/transport.md)、[F1 协议](docs/design-docs/contract-notes.md)，按范围读 [任务信封模式](contracts/v1.schema.json) 或 [观察契约](contracts/observer-v1.md)及[响应模式](contracts/observer-v1.schema.json) |

接口、测试或质量规则变更时，先读[质量规范](docs/testing/README.md)和[组件接口用例](docs/testing/interface-cases/cases.md)。

提交评审前按[变更同步表](docs/DEVELOPMENT.md#按变更同步文档)核对写回位置。其他设计入口见[设计索引](docs/design-docs/index.md)。

## 仓库顶层目录用途与职责

| 目录 | 用途与职责边界 |
| --- | --- |
| `server/` | Go 服务端，负责 HTTP 接口、授权、任务与协作状态和持久化。 |
| `local/` | Node.js 本地 CLI、守护进程与宿主适配，负责本机执行、协作和结果回传。 |
| `web/` | 观察页和工作台的静态资源、Go 嵌入与挂载，以及页面测试。 |
| `contracts/` | 跨组件共享的版本化协议模式、观察响应契约与规范化哈希代码。 |
| `skills/` | 随项目分发的代理技能，说明如何通过 Connie CLI 协作。 |
| `docs/` | 产品与设计说明、开发规则、执行计划、过程记录和质量规范。 |
| `scripts/` | 命令启动、安装、发行构建及发行清单工具。 |
| `tests/` | `tests/integration/` 存放契约、HTTP 模拟、冷启动及真实宿主等跨组件验证。`tests/fixtures/` 存放可复用的合成样例与测试向量。 |

Go 单元测试（`*_test.go`）和模块内单测（`*.test.mjs`）就近放在各自的源码目录。

根目录标准文件为 `README.md`、`AGENTS.md`、`Dockerfile`、`.dockerignore`、`compose.yaml`、`config.example.json`、`go.mod`、`go.sum`、`package.json`、`package-lock.json` 和 `.gitignore`。

## 按目录归档文档

仓库根目录禁止放置协议说明、设计笔记、研发上下文和过程文档。协议与设计资料归档到 docs/design-docs/，执行计划与过程记录归档到 docs/exec-plans/，质量规范与验收用例归档到 docs/testing/。提交、评审和验收时按[开发规则](docs/DEVELOPMENT.md#评审核对可观察的行为)核对根目录。

## 以任务授权约束操作

当前入口基于[仓库说明](README.md)和[实施计划](docs/exec-plans/completed/context-system-20261124.md)。阅读和同步顺序是本次文档设计。文档独立静态复核已通过，计划已归档。测试、Git 写入和合并仍须另行授权。

归档计划的授权限于计划列出的文档。后续变更和验证以对应任务的授权为准。Git 检查默认只读。运行测试、监听、启动模型、暂存、提交、推送和合并均需明确授权。

入口、目录职责或授权范围变化时，维护者更新本页。
