# 仓库开发指南

Connie 是面向开发者与运维人员的本地多 Agent 协同工具：由服务端维护空间、任务、审批与事件状态，本地端负责 CLI、守护进程与 Codex 宿主执行，Web 工作台用于审批、跟踪进度与审阅结果。本指南适用于所有在本仓库工作的编码代理与维护者。

## 适用范围与阅读顺序

每项任务开始前先读本页。仓库根目录的 `AGENTS.md` 是编码 Agent 的入口，不要假设工具会自动加载，也不要把本页搬进 `docs/`。`docs/` 根目录只保留[文档分类](docs/AGENTS.md)这一页。动手前先读[产品设计](docs/product-design/product-design.md)，再按改动范围从该入口查阅相关说明。

- **研发规范（`docs/engineering/`）**：见[代码审查规范](docs/engineering/code-review.md)。
- [产品设计](docs/product-design/product-design.md)包含工作台的视觉与交互原则。改动 `web/` 时补读[产品信息架构](docs/product-design/information-architecture.md)。
- **技术设计（`docs/technical-design/`）**：从[技术设计目录](docs/technical-design/AGENTS.md)按需查阅。改动 `internal/server/` 时，查阅[架构](docs/technical-design/architecture.md)中的组件职责、协作协议、执行与恢复及本机运行说明。

如果任务是评审这个仓库的 PR，必须严格按照[代码审查规范](docs/engineering/code-review.md)执行。

目录职责、文档分类、边界约束或验证流程变化时，在同一变更中更新本页，保持阅读指引简明。

## 目录结构与职责边界

| 目录 | 用途、职责与硬约束 |
| --- | --- |
| `cmd/connie/` | Go 单二进制的唯一入口，构建目标为 `./cmd/connie`。 |
| `internal/` | 内部 Go 实现。改动前阅读对应分组的说明：[CLI](internal/cli/AGENTS.md)、[协调服务端](internal/server/AGENTS.md)、[本机端](internal/local/AGENTS.md)、[跨端基础包](internal/pkg/AGENTS.md)。保持零 CGO 跨平台编译及冻结观察面行为。 |
| `web/` | 前端工作台（`/workbench/`）与只读观察页（`/observe/`）的静态 JS/CSS/HTML 资源、Go 嵌入挂载与前端单测。前端继续采用 JS 技术栈；`/observe/` 及其静态文件为冻结面，非明确授权不得修改。 |
| `skills/` | `instructions/` 集中维护 Agent 启动指令、工具说明和本轮提醒。`collab/` 提供按需查阅的协作指南和 CLI 参考。权限与消息路由由宿主和服务端代码判断。 |
| `docs/` | `engineering/` 收录研发规范与[代码审查规范](docs/engineering/code-review.md)，`product-design/` 收录产品交互设计，`technical-design/` 收录架构与存储设计；主要技术决策记在 [decisions.md](docs/technical-design/decisions.md)。分类见 [AGENTS.md](docs/AGENTS.md)。 |
| `scripts/` | 启动、安装、发行构建与校验和清单脚本。 |
| `tests/` | 跨组件验证与共享测试数据：`tests/integration/` 放 HTTP L1、冷启动与真实宿主集成测试；`tests/fixtures/` 放合成样例。 |

- **测试就近原则**：Go 包内测试（`*_test.go`）和工作台单测（`web/*.test.mjs`）放在各自源码目录。黑盒集成测试与共享样例放在 `tests/`。需要访问 Daemon 包内状态的 Server 集成测试保留在 Daemon 包，命名以 `TestDaemonServerIntegration` 开头，由集成测试命令执行。
- **根目录整洁约束**：[目录白名单](.github/lint/repository.json)规定顶层及受管子目录的准入项。**禁止在根目录放置协议说明、设计笔记、研发上下文或过程文档**，统一归档到 `docs/` 对应目录。

## 研发规范

迭代时先跑最小相关检查，高风险或跨模块改动须扩大回归范围；汇报结果时如实说明实际执行了哪些命令以及哪些检查未运行。

在仓库根目录运行 `sh scripts/lint.sh all`。可将 `all` 替换为 `structure`、`go`、`web`、`docs` 或 `security-workflow` 单独验证。`structure` 同时检查 Go 参数命名（包括测试与各平台源码）、文件长度、存量超限函数的物理行数与跨端及服务端分层导入。导入检查覆盖测试与各平台源码，[存量清单](.github/lint/import-boundaries.json)只允许删减。`external-links` 单独联网运行。规则总览见 [Lint 维护指南](.github/lint/README.md)，工具版本见 [tools.lock.json](.github/lint/tools.lock.json)。本地入口使用 PATH 上的锁定版本和已缓存的 Go 依赖。

PR 和推送到 `main` 时，CI 会运行 [Lint（lint.yml）](.github/workflows/lint.yml)及[测试工作流（unit-tests.yml）](.github/workflows/unit-tests.yml)。测试结果分为工作台、本机端、服务端三组单测，以及一组包含安装器的集成测试。

每次功能改动都要验证核心链路。用工作台发送消息，确认收到与该消息 ID 对应的 Router 最终回复，系统欢迎语和投递回执均不算回复。涉及权限变更时还须检查未授权拦截、用户授权及实际执行结果。区分模拟宿主回归与真实 Codex 验收，若受登录或用户确认阻塞，说明停在哪一步。

按改动范围运行对应测试。

| 改动范围 | 推荐检查命令 |
| --- | --- |
| 工作台前端（`web/`） | `node --check web/workbench.js && npm test` |
| 本机端 Go 单测（`cmd/`、`internal/cli/`、`internal/local/`、`internal/pkg/`、`skills/`） | `npm run test:go:local` |
| 服务端 Go 单测（`internal/server/`、`web/` 中的 Go 静态资源测试） | `npm run test:go:server` |
| 全部 Go 单测 | `npm run test:go` |
| 全部集成测试（Go 与安装器） | `npm run test:integration` |
| Go 集成测试（黑盒生命周期与 Daemon、Server 协作） | `npm run test:go:integration` |
| 安装器集成测试 | `npm run test:installer:integration` |
| 纯文档改动 | 校验改动与引用范围内的相对链接有效，并运行 `git diff --check`（汇报时明确说明未运行代码测试） |

## 构建发布流程

从仓库根目录运行。构建需要 Go 1.26.0 或兼容的更新版本。先填充 Go 依赖缓存，打包脚本随后离线运行。Node.js 24 用于 JS 测试。

```sh
go mod download
scripts/build-release.sh darwin/arm64 dev ./tmp/releases
archive=./tmp/releases/connie-dev-darwin-arm64.tar.gz
scripts/install.sh "$archive" "$(awk 'NR == 1 {print $1}' "$archive.sha256")"
```

[发布工作流](.github/workflows/release.yml)在推送 `v*` 标签后运行，也支持手动提供版本。目标为 Darwin 和 Linux 各自的 `amd64` 与 `arm64`，资产采用 `.tar.gz`。Windows 安装器在 WSL 2 内选择对应 Linux 归档。工作流上传所有归档、逐包 `.sha256` 和汇总 `SHA256SUMS.txt`。

安装器默认读取 GitHub 的 `releases/latest/download`。`CONNIE_VERSION` 可指定标签并改读 `releases/download/<tag>`；`CONNIE_REPO` 可切换 GitHub 仓库；`CONNIE_RELEASE_BASE_URL` 可指定直接包含归档及 `SHA256SUMS.txt` 的 HTTPS 下载目录；测试可设置 `CONNIE_ALLOW_INSECURE_LOOPBACK=1` 允许回环 HTTP。
