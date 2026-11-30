# 仓库开发指南

Connie 是面向开发者与运维人员的本地多 Agent 协同工具：由服务端维护空间、任务、审批与事件状态，本地端负责 CLI、守护进程与 Codex 宿主执行，Web 工作台用于审批、跟踪进度与审阅结果。本指南适用于所有在本仓库工作的编码代理与维护者。

## 适用范围与阅读顺序

- 每项任务开始前先读本页，不要假设工具会自动加载仓库指令。
- 动手前按顺序通读核心基线：本页与[产品设计](docs/product-design/PRODUCT_DESIGN.md)。
- 按本次改动目录补读对应设计依据：
  - 改 `server/`：[架构](docs/technical-design/architecture.md)、[存储](docs/technical-design/storage.md)、[协作恢复](docs/technical-design/architecture.md#协作恢复)、[协作协议](docs/technical-design/architecture.md#router-协作协议)、[日志规范](docs/engineering/logging.md)，并对照[协同模式](contracts/collab-v1/index.schema.json)与[任务信封模式](contracts/v1.schema.json)。
  - 改 `web/`：[工作台说明](docs/product-design/web-ui.md)、[页面说明](web/README.md)、[产品设计](docs/product-design/PRODUCT_DESIGN.md)、[服务端观察说明](server/OBSERVER.md)。
  - 改 `contracts/`：[任务协议](docs/technical-design/architecture.md#信封保留业务身份和执行目标)与[协作协议](docs/technical-design/architecture.md#router-协作协议)，并对照 [协同模式](contracts/collab-v1/index.schema.json) 与 [任务信封模式](contracts/v1.schema.json)。
- 维护原则：当目录职责、边界约束或验证流程变化时，在同一变更中同步更新本页；不要在本页堆砌历史流水账、依赖版本清单或重复规则。更多设计入口见 [文档分类](docs/AGENTS.md)。

## 目录结构与职责边界

| 目录 | 用途、职责与硬约束 |
| --- | --- |
| `server/` | Go 单二进制，包含本地 CLI、Daemon、Codex 宿主适配与服务端。服务端负责 HTTP 接口、鉴权、空间/成员/任务/审批状态机与 SQLite 持久化。保持零 CGO 跨平台可编译；不破坏冻结观察面接口。 |
| `web/` | 前端工作台（`/workbench/`）与只读观察页（`/observe/`）的静态 JS/CSS/HTML 资源、Go 嵌入挂载与前端单测。前端继续采用 JS 技术栈；`/observe/` 及其静态文件为冻结面，非明确授权不得修改。 |
| `contracts/` | 跨组件共享的版本化 JSON Schema 与规范化哈希实现。协作契约按业务模块拆分在 `contracts/collab-v1/`。任何字段增删须同步服务端、本地端、前端及契约测试。 |
| `skills/` | 随项目分发的代理技能模板，说明外部 Agent 如何通过 Connie CLI 协作。 |
| `docs/` | `engineering/` 收录研发规范（含日志），`product-design/` 收录产品交互设计，`technical-design/` 收录架构与存储设计；主要技术决策记在 [decisions.md](docs/technical-design/decisions.md)。分类见 [AGENTS.md](docs/AGENTS.md)。 |
| `scripts/` | 启动、安装、发行构建与校验和清单脚本。 |
| `tests/` | 跨组件验证与共享测试数据：`tests/integration/` 放契约、HTTP L1、冷启动与真实宿主集成测试；`tests/fixtures/` 放合成样例与标准哈希向量。 |

- **测试就近原则**：Go 单元测试（`*_test.go`）和模块内单测（`web/*.test.mjs`）就近放在各自源码目录；跨模块集成测试与共享样例统一放在 `tests/`。
- **根目录整洁约束**：[目录白名单](.github/lint/repository.json)规定顶层及受管子目录的准入项。**禁止在根目录放置协议说明、设计笔记、研发上下文或过程文档**，统一归档到 `docs/` 对应目录。

## 研发规范

迭代时先跑最小相关检查，高风险或跨模块改动须扩大回归范围；汇报结果时如实说明实际执行了哪些命令以及哪些检查未运行。

在仓库根目录运行 `sh scripts/lint.sh all`。可将 `all` 替换为 `structure`、`go`、`web`、`docs-contracts` 或 `security-workflow` 单独验证。`external-links` 单独联网运行。规则总览见 [Lint 维护指南](.github/lint/README.md)，工具版本见 [tools.lock.json](.github/lint/tools.lock.json)。本地入口使用 PATH 上的锁定版本和已缓存的 Go 依赖。

按改动范围运行对应测试。

| 改动范围 | 推荐检查命令 |
| --- | --- |
| Go 服务端（`server/`） | `npm run test:go`（覆盖全部 Go 包和黑盒测试） |
| 契约、工作台和安装器 | `npm test` |
| 工作台前端（`web/`） | `node --check web/workbench.js && node --test --test-isolation=none web/workbench.test.mjs` |
| 无 Node 黑盒生命周期 | `go test -mod=readonly -v ./tests/integration` |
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
