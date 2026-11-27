# 按变更范围评审并同步记录

## 评审核对可观察的行为

评审者核对改动范围和授权，逐条核对事实来源。跨端变更检查 Go、Node 和契约的一致性。持久化改动检查旧数据、原子性、重试和重放。证据不足时保留未决状态。描述请求受理时，只写受理事实。执行成功需要对应证据。

提交前，变更作者检查根目录和变更清单，确认顶层文件仅承担仓库入口、构建、配置或依赖管理等职责。新增或迁移的协议说明、设计笔记、研发上下文和过程文档须归入 docs/ 对应目录。Code Review 时，评审者复核根目录、文档归档位置及受影响的引用。

单元测试断言可观察行为及相关风险。优先使用可重复的合成数据，覆盖边界和失败。用输入和公开结果表达断言，避免复刻实现。模拟结果只证明模拟场景。

## 仓库声明四个测试脚本

以下入口来自 [`package.json`](../package.json)，均从仓库根目录运行。

| 入口 | 脚本 |
| --- | --- |
| `npm test` | `env -u CONNIE_TEST_LOOPBACK node --test --test-isolation=none tests/integration/contract-test.mjs local/local.test.mjs local/logging.test.mjs local/collab.test.mjs local/collab-cli.test.mjs local/app-server-adapter.test.mjs local/codex-capabilities.test.mjs` |
| `npm run test:go` | `GOPROXY=off GOTOOLCHAIN=local GOCACHE="$PWD/.gocache" go test -race -mod=readonly -v ./server/...` |
| `npm run test:l2:real` | `node tests/integration/real-codex-l2.mjs`，需获准的宿主、独立登录和真实终端。 |
| `npm run test:l1:http` | `node tests/integration/http-l1.mjs`，验收用 `CONNIE_TEST_LOOPBACK=1 npm run test:l1:http`。 |

Node 需要 `node:sqlite`。缺少锁文件依赖 `pino` 时，`local/local.test.mjs` 和
`local/logging.test.mjs` 无法运行。独立 HTTP L1 需要 TCP 回环和 Unix socket，
使用 Go Server、Node Daemon 和 mock 宿主。验证证据见[质量规范](testing/README.md)。

GitHub Release 工作流定义见下文。远程平台规则与必过检查仍待核验。

## 按组件质量要求验收

命令、风险条件和适用范围见[质量规范](testing/README.md)。组件用例放在 [interface-cases/](testing/interface-cases/) 的[固定用例页](testing/interface-cases/cases.md)。

| 规则 | 规范要求通过 | 历史文档归档证据 |
| --- | --- | --- |
| 组件构建与语法 | Go 服务库包编译和入口构建须通过。JavaScript 用 `node --check <file>` 逐文件检查。导入检查须先审阅整个导入链的副作用。 | 未构建、解析或导入。源码指南保留构建命令，包脚本缺少构建和语法入口。 |
| 核心路径单元测试 | 鼓励核心路径测试。纳入验收的用例须通过，无全覆盖指标。 | 历史文档归档轮次未运行测试脚本。 |
| 静态约束 | 现有命令按实际约束通过。Go 使用只读模块模式，测试包含工具链默认 vet 子集。 | 未运行构建、测试或 vet。反模式检测器尚未实施，文档差异检查只用于评审。 |
| 组件接口 | 本轮定义的组件层验收只要求适用接口测试通过，核对请求前置、响应、状态及副作用。 | 未执行接口测试。现有测试引用见固定用例页，合成和真实边界分别标明。 |

## 按变更同步文档

下表是本次建立的维护规则。变更作者更新受影响的事实和验证状态，并在评审记录中逐行标记「已同步」或记录「不适用」及原因。独立评审者核对标记、原因和写回位置。

| 变更 | 写回位置 |
| --- | --- |
| 产品闭环、生产接入、运行验证 | [产品设计](PRODUCT_DESIGN.md)、[仓库说明](../README.md)、[架构](design-docs/architecture.md)，接入或验证欠项记入[技术债](exec-plans/tech-debt-tracker.md)。影响交互时，同时更新[产品设计](PRODUCT_DESIGN.md)。 |
| Go 或 Node 数据、持久化与重放 | [架构](design-docs/architecture.md)、[存储](design-docs/storage.md)、[恢复](design-docs/recovery.md)和[决策约束](design-docs/decisions.md)。影响协议时同时执行契约行。 |
| 持久化或迁移 | 同步上行，并更新[存储](design-docs/storage.md)、相关组件说明和[技术债](exec-plans/tech-debt-tracker.md)。涉及观察迁移时更新[服务端观察说明](../server/OBSERVER.md)。 |
| 组件边界或技术决策 | 同步[架构](design-docs/architecture.md)、[决策约束](design-docs/decisions.md)和[设计索引](design-docs/index.md)。 |
| Web 观察交互与服务状态 | [产品设计](PRODUCT_DESIGN.md)、[页面说明](../web/README.md)、[服务端观察说明](../server/OBSERVER.md)。影响观察契约时同时更新[观察契约](../contracts/observer-v1.md)和[响应模式](../contracts/observer-v1.schema.json)。影响来源隔离时同时更新[架构](design-docs/architecture.md)和[决策约束](design-docs/decisions.md)。 |
| 契约、HTTP 传输或跨端语义 | [协议](design-docs/protocol.md)、[恢复](design-docs/recovery.md)、[决策约束](design-docs/decisions.md)、[架构](design-docs/architecture.md)、[F1 协议](design-docs/contract-notes.md)、[F1 模拟传输](design-docs/transport.md)，按影响更新[任务信封模式](../contracts/v1.schema.json)或[观察契约](../contracts/observer-v1.md)及[响应模式](../contracts/observer-v1.schema.json)。影响交互时，同时更新[产品设计](PRODUCT_DESIGN.md)。 |
| 日志字段、事件、脱敏、缓冲、退出或收集责任 | 变更作者更新[日志设计](design-docs/logging.md)及受影响的 [Server 日志说明](../server/LOGGING.md)、[Local 日志说明](../local/LOGGING.md)。安全或可观测性边界变化时同步[架构](design-docs/architecture.md)。 |
| 设计来源、版本取代或证据边界 | 变更作者更新[来源矩阵](design-docs/source-map.md)、[设计索引](design-docs/index.md)和对应设计页，记录迁入、未迁入及原因。 |
| 对外用法或验证表述 | 同步[仓库说明](../README.md)中的中文和英文。 |
| 公开入口、阅读链或文档路径 | 核对[任务入口](../AGENTS.md)、[仓库导航](../README.md)和[设计索引](design-docs/index.md)，更新每处受影响的链接及锚点。 |
| 测试、CI 或评审规则 | [开发规则](DEVELOPMENT.md)，同步[质量规范](testing/README.md)和[组件接口用例](testing/interface-cases/cases.md)。影响运行说明或验证记录时同步[仓库说明](../README.md)。仓库说明中的运行与验证表述已同步。 |
| 实施状态、风险或遗留事项 | [当前计划](exec-plans/completed/context-system-20261124.md)和[技术债](exec-plans/tech-debt-tracker.md)。 |

## 独立验收后才归档计划

实施者在活动计划中记录范围、证据、风险、阻塞和验收条件。完成自查后标记「已实施、待独立验收」。独立测试人员记录验收结果。验收通过并获准归档后，维护者将计划移到 `docs/exec-plans/completed/` 并更新入口链接。归档和合并分别授权。

## 经验以证据和适用条件为准

变更作者负责写记录，先查现有计划、技术债和开发规则。发现重复记录时更新原条目。来源变化时，将原记录标为失效或已替代，并写明原因。每条经验或测试、lint 候选都须记录证据、状态、适用条件，以及复核负责人或复核触发条件。变更作者按风险和可复现性登记测试或 lint 候选。测试人员独立核查，维护者据此更新规则。本次只登记候选。候选为检查文档相对链接和锚点，以及核对两套默认脚本的文档覆盖清单。新增的静态候选覆盖未处理的 Go 错误、动态拼接 SQL、动态执行与子进程，以及库模块顶层副作用。检测范围和例外见[质量规范](testing/README.md)。候选均尚未实施。本轮未新增测试或 lint 实现，也未改测试脚本。

脚本、评审规则、证据或归档流程变化时，维护者更新本页。

## 从源码构建发行包

从仓库根目录运行。需要 Node.js 24、Go 1.26.0 或兼容的更新版本。Windows 打包还需要 Python 3。先填充依赖缓存，打包脚本随后离线运行。

```sh
npm ci --ignore-scripts
go mod download
scripts/build-release.sh darwin/arm64 dev ./tmp/releases
archive=./tmp/releases/connie-dev-darwin-arm64.tar.gz
scripts/install.sh "$archive" "$(awk 'NR == 1 {print $1}' "$archive.sha256")"
```

[发布工作流](../.github/workflows/release.yml)在推送 `v*` 标签后运行，也支持手动提供版本。省略版本时使用选中的标签，分支上默认用 `v0.1.0`。正式包名包含完整标签。目标为 Darwin、Linux 和 Windows 各自的 `amd64` 与 `arm64`。Darwin 和 Linux 使用 `.tar.gz`，Windows 使用包含对应 Linux 运行时及 `connie.cmd` 的 WSL 2 安装 ZIP。工作流上传所有归档、逐包 `.sha256` 和汇总 `SHA256SUMS.txt`。

发布按最终标签互斥。同标签重跑会覆盖资产、更新发布说明并发布中断留下的草稿。

两个安装器默认读取 GitHub 的 `releases/latest/download`，设置 `CONNIE_VERSION` 后读取 `releases/download/<tag>`。`CONNIE_REPO` 可切换 GitHub 仓库。`CONNIE_RELEASE_BASE_URL` 可指定直接包含归档及 `SHA256SUMS.txt` 的 HTTPS 下载目录。测试可设置 `CONNIE_ALLOW_INSECURE_LOOPBACK=1` 允许回环 HTTP。Windows 将运行时安装在默认 WSL 发行版的用户目录，Windows 启动器位于 `%LOCALAPPDATA%\Connie\bin\<tag>`。支持续装的发行包经重新校验确认 WSL 目录与包内清单一致后，可重试写入启动器和用户 Path。
