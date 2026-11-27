# 仓库开发指南

Connie 是面向开发者与运维人员的本地多 Agent 协同工具：由服务端维护空间、任务、审批与事件状态，本地端负责 CLI、守护进程与 Codex 宿主执行，Web 工作台用于审批、跟踪进度与审阅结果。本指南适用于所有在本仓库工作的编码代理与维护者。

## 适用范围与阅读顺序

- 每项任务开始前先读本页，不要假设工具会自动加载仓库指令。
- 动手前按顺序通读核心基线：本页与[产品设计](docs/PRODUCT_DESIGN.md)。
- 按本次改动目录补读对应设计依据：
  - 改 `server/` 或 `local/`：[架构](docs/design-docs/architecture.md)、[存储](docs/design-docs/storage.md)、[协议](docs/design-docs/protocol.md)、[恢复](docs/design-docs/recovery.md)、[日志](docs/design-docs/logging.md)、[决策约束](docs/design-docs/decisions.md)、[Router 与本地协同基线](docs/design-docs/router-local-collab.md)。
  - 改 `web/`：[工作台说明](docs/design-docs/web-ui.md)、[页面说明](web/README.md)、[产品设计](docs/PRODUCT_DESIGN.md)、[服务端观察说明](server/OBSERVER.md)。
  - 改 `contracts/`：[决策约束](docs/design-docs/decisions.md)、[F1 协议](docs/design-docs/contract-notes.md)、[F1 模拟传输](docs/design-docs/transport.md)，并对照 [协同模式](contracts/collab-v1/index.schema.json) 与 [任务信封模式](contracts/v1.schema.json)。
- 维护原则：当目录职责、边界约束或验证流程变化时，在同一变更中同步更新本页；不要在本页堆砌历史流水账、依赖版本清单或重复规则。更多设计入口见 [设计索引](docs/design-docs/index.md)。

## 目录结构与职责边界

| 目录 | 用途、职责与硬约束 |
| --- | --- |
| `server/` | Go 服务端，负责 HTTP 接口、鉴权、空间/成员/任务/审批状态机与 SQLite 持久化。保持零 CGO 跨平台可编译；不破坏冻结观察面接口。 |
| `local/` | 本地 CLI、守护进程与 Codex 宿主适配，负责本机启动、协作指令与结果回传。（架构演进方向：CLI 与守护进程逐步向 Go 单二进制收敛，过渡期内改动仍须保持契约一致。） |
| `web/` | 前端工作台（`/workbench/`）与只读观察页（`/observe/`）的静态 JS/CSS/HTML 资源、Go 嵌入挂载与前端单测。前端继续采用 JS 技术栈；`/observe/` 及其静态文件为冻结面，非明确授权不得修改。 |
| `contracts/` | 跨组件共享的版本化 JSON Schema 与规范化哈希实现。协作契约按业务模块拆分在 `contracts/collab-v1/`。任何字段增删须同步服务端、本地端、前端及契约测试。 |
| `skills/` | 随项目分发的代理技能模板，说明外部 Agent 如何通过 Connie CLI 协作。 |
| `docs/` | 全部产品与技术设计说明：`docs/PRODUCT_DESIGN.md` 放产品与交互设计，`docs/design-docs/` 放协议与架构设计。 |
| `scripts/` | 启动、安装、发行构建与校验和清单脚本。 |
| `tests/` | 跨组件验证与共享测试数据：`tests/integration/` 放契约、HTTP L1、冷启动与真实宿主集成测试；`tests/fixtures/` 放合成样例与标准哈希向量。 |

- **测试就近原则**：Go 单元测试（`*_test.go`）和模块内单测（`local/*.test.mjs`、`web/*.test.mjs`）就近放在各自源码目录；跨模块集成测试与共享样例统一放在 `tests/`。
- **根目录整洁约束**：[目录白名单](.github/lint/repository.json)规定顶层及受管子目录的准入项。**禁止在根目录放置协议说明、设计笔记、研发上下文或过程文档**，统一归档到 `docs/` 对应目录。

## 开发与验证

迭代时先跑最小相关检查，高风险或跨模块改动须扩大回归范围；汇报结果时如实说明实际执行了哪些命令以及哪些检查未运行。

在仓库根目录运行 `sh scripts/lint.sh all`。可将 `all` 替换为 `structure`、`go`、`web`、`docs-contracts` 或 `security-workflow` 单独验证。`external-links` 单独联网运行。规则总览见 [Lint 维护指南](.github/lint/README.md)，工具版本见 [tools.lock.json](.github/lint/tools.lock.json)。本地入口使用 PATH 上的锁定版本和已缓存的 Go 依赖。

按改动范围运行对应测试。

| 改动范围 | 推荐检查命令 |
| --- | --- |
| Go 服务端（`server/`） | `npm run test:go`（等同 `go test -race -mod=readonly -v ./server/...`） |
| 本地端与契约（`local/`、`contracts/`） | `npm test` |
| 工作台前端（`web/`） | `node --check web/workbench.js && node --test --test-isolation=none web/workbench.test.mjs` |
| 跨进程 HTTP 联调 | `CONNIE_TEST_LOOPBACK=1 npm run test:l1:http` |
| 冷启动安装包验证 | `CONNIE_RELEASE_DIR=<发行目录> node --test tests/integration/cold-start.test.mjs` |
| 纯文档改动 | 校验改动与引用范围内的相对链接有效，并运行 `git diff --check`（汇报时明确说明未运行代码测试） |

## 从源码构建与发布

从仓库根目录运行。需要 Node.js 24、Go 1.26.0 或兼容的更新版本。Windows 打包还需要 Python 3。先填充依赖缓存，打包脚本随后离线运行。

```sh
npm ci --ignore-scripts
go mod download
scripts/build-release.sh darwin/arm64 dev ./tmp/releases
archive=./tmp/releases/connie-dev-darwin-arm64.tar.gz
scripts/install.sh "$archive" "$(awk 'NR == 1 {print $1}' "$archive.sha256")"
```

[发布工作流](.github/workflows/release.yml)在推送 `v*` 标签后运行，也支持手动提供版本。目标为 Darwin、Linux 和 Windows 各自的 `amd64` 与 `arm64`：Darwin 和 Linux 使用 `.tar.gz`，Windows 使用包含对应 Linux 运行时及 `connie.cmd` 的 WSL 2 安装 ZIP。工作流上传所有归档、逐包 `.sha256` 和汇总 `SHA256SUMS.txt`。

安装器默认读取 GitHub 的 `releases/latest/download`。`CONNIE_VERSION` 可指定标签并改读 `releases/download/<tag>`；`CONNIE_REPO` 可切换 GitHub 仓库；`CONNIE_RELEASE_BASE_URL` 可指定直接包含归档及 `SHA256SUMS.txt` 的 HTTPS 下载目录；测试可设置 `CONNIE_ALLOW_INSECURE_LOOPBACK=1` 允许回环 HTTP。

## 协议、状态与安全边界

- **冻结面保护**：`/observe/`（`web/index.html`、`web/app.js`、`web/app.css`）为只读冻结观察面，无明确要求禁止改动。这三个文件豁免 Biome 检查。
- **契约与哈希严格一致**：严格拒绝非法 UTF-8、重复键和非规范整数；`content_hash` / `binding_hash` 必须通过 `tests/fixtures/contracts/hash-vectors.json` 跨端向量校验。
- **SQLite 原子性与幂等**：写操作、确认审批消费、状态流转与事件序号单调递增须在事务内原子提交；重放不得产生重复执行或状态回滚；审批过期按 `now >= expires_at` 判定，原绑定不可静默延长。
- **证据诚实原则**：受控执行状态与终态必须有真实宿主证据，不得用进程退出或无依据自报伪装受控证据；未验证或证据不足时保守落入 `unknown`，禁止自动重试启动。
- **凭据与路径安全**：**严禁读取、复制或外传 `~/.codex/auth.json` 等用户宿主凭据**；非回环监听与外部写操作默认保持严格门禁；对外展示名称与日志须经过凭据与敏感路径脱敏，避免泄露密钥或隐藏目录。

## 前端与工作台规则

- `web/` 保持轻量原生 JS 技术栈并通过 Go `embed` 随服务端分发，不随意引入重型构建链路。
- 全部动态内容必须使用纯 DOM 文本节点渲染，禁止使用 `innerHTML` 拼接未转义数据。
- 工作台轮询与状态刷新必须保护用户正在输入的草稿、焦点与滚动位置，避免打断审批与交互。
- 列表展示面向人类消费：成员与任务优先展示可读名称而非原始 64 位哈希，长名称单行省略，状态徽章固定不换行、不被挤压。

## 变更与交付规范

- 使用清晰、原子化的 Conventional Commits 提交（如 `feat(workbench): ...`、`fix(server): ...`、`docs: ...`）。
- 提交与评审前逐项核对：
  1. 根目录无新增上下文、笔记或临时文件；
  2. 按变更同步规则，改动目录、协议、存储、日志、Web 或对外用法时，在同一变更中同步更新「适用范围与阅读顺序」中对应的设计文档、契约与 `README.md`（中英文）；
  3. 仅在明确授权范围内执行 Git 写入、推送、发版或合并操作，不越权强推或直接合入 `main`。
- 涉及 UI 或交互改动时，在 PR 描述中说明验证方式并尽量附实机截图或验证证据。

## 公开仓库写作规范

本仓库为公开仓库。PR 标题与描述、提交信息、代码注释、测试样例、文档、截图和评论均对所有人可见，且合入 `main` 后的历史永久留存。

- 只写仓库读者可通过代码、测试和公开产品行为直接验证的内容；不要写入内部讨论过程、未公开商业信息、内部主机名、私人本机绝对路径、生产日志或内部审批人信息。
- 说明改动动机时，直接陈述代码与产品行为的效果，不要把内部指令或过程流水账搬进公开提交记录。
- 安全修复只描述修正后的正确行为与防护边界，不在公开 PR 或 Issue 中披露未修漏洞的利用方式或暴露窗口。
- 每次执行 `git push`、`gh pr create` 或 `gh pr edit` 前，按本节逐条复核标题、描述与提交信息。
