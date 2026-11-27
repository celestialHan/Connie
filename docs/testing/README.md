# 按组件质量要求验收

评审者按变更范围选检查，记录执行结果和证据。在获准环境中从仓库根目录运行命令。本轮只完善规范和[接口用例](interface-cases/cases.md)。文档独立静态复核已通过，本轮未运行检查命令。开发流程见[开发规则](../DEVELOPMENT.md)。

## 验收检查根目录与文档归档

验收者检查工作区根目录和变更清单，确认根目录没有协议说明、设计笔记、研发上下文或过程文档。新增或迁移的此类文档须在 docs/ 对应目录，受影响的本地链接须能解析到目标。将核对结果记入验收记录。

## 组件通过构建或语法检查

**规范要求通过。** Go 服务库通过包编译，服务入口通过可执行文件构建。以下命令沿用[源码打包说明](../DEVELOPMENT.md#从源码构建发行包)和[开发规则](../DEVELOPMENT.md)中的离线参数。执行前准备本地模块缓存和输出目录。

```sh
GOPROXY=off GOTOOLCHAIN=local GOCACHE="$PWD/.gocache" go build -mod=readonly ./server/...
GOPROXY=off GOTOOLCHAIN=local GOCACHE="$PWD/.gocache" go build -mod=readonly -buildvcs=false -o ./tmp/connie-source/connie-server ./server/cmd/connie-server
```

当前 JavaScript 源码没有编译步骤，仓库不使用 TypeScript。对受影响的 JavaScript 源文件逐个运行 `node --check <file>`。Node 的内置解析器只检查指定文件。它不加载依赖、不执行 `import.meta.main`，也无法证明 `node:sqlite` 和 `pino` 可加载。语法检查和导入检查均不算单元测试。

只有读过目标模块及其导入依赖的顶层代码后，才做导入检查。整个导入链须无监听、数据库打开、文件写入和模型启动等顶层副作用。下列入口有单独边界。

| 入口 | 检查边界 |
| --- | --- |
| [`local/cli.mjs` 第 80–84 行](../../local/cli.mjs#L80-L84) | 禁止把 `node local/cli.mjs` 当作加载检查。直接执行会进入 CLI，合法参数可启动守护进程并打开数据库。普通导入受 `import.meta.main` 保护，仍会求值依赖。 |
| [`local/core-smoke.mjs` 第 208–238 行](../../local/core-smoke.mjs#L208-L238) | 模块顶层读取参数并分派 `prepare` 或 `run`，失败时设置退出码。禁止导入或执行 `node local/core-smoke.mjs` 作为加载检查。`run` 设计为启动真实模型。 |
| [`tests/integration/http-l1.mjs`](../../tests/integration/http-l1.mjs) | 有显式许可才构建并启动临时 Go Server 与 Node Daemon。加载检查使用 `node --check`。 |
| [`local/collab-smoke.mjs`](../../local/collab-smoke.mjs) | 默认拒绝真实 L2 执行。加载检查使用 `node --check`。 |
| `*.test.mjs` | 通过对应测试入口评估。禁止直接执行或导入作为加载检查。现有测试可启动子进程、打开数据库或监听。 |
| [`web/app.js` 第 3–12 行](../../web/app.js#L3-L12) | 可用 `node --check` 解析。顶层通过 `byId` 调用 `document.getElementById`。用 Node 加载该浏览器脚本不能验证其行为。 |

**本轮未执行/既有证据。** 未运行构建、语法或导入检查。[`go.mod` 第 3–5 行](../../go.mod#L3-L5)声明 Go `1.26.0` 和 `modernc.org/sqlite v1.63.0`。[`package.json` 第 6–8 行](../../package.json#L6-L8)和[锁文件](../../package-lock.json#L6-L10)声明直接依赖 `pino 10.4.0`。Node 须支持 `node:sqlite` 和 `import.meta.main`，仓库未声明最低版本。当前包脚本没有 `node --check` 或 Go 构建入口。

## 核心路径优先增加单元证据

**规范要求通过。** 鼓励为核心路径增加单元测试。纳入本次验收的现有或新增用例须通过。按风险覆盖状态变化、输入边界和失败恢复。仓库未设全覆盖指标。

当前测试入口如下。结果见 [Router MVP 执行计划](../exec-plans/router-local-mvp.md)。

| 入口 | 实际脚本 |
| --- | --- |
| `npm test` | `env -u CONNIE_TEST_LOOPBACK node --test --test-isolation=none tests/integration/contract-test.mjs local/local.test.mjs local/logging.test.mjs local/collab.test.mjs local/collab-cli.test.mjs local/app-server-adapter.test.mjs` |
| `npm run test:go` | `GOPROXY=off GOTOOLCHAIN=local GOCACHE="$PWD/.gocache" go test -race -mod=readonly -v ./server/...` |

`CONNIE_TEST_LOOPBACK=1 npm run test:l1:http` 独立运行双进程 L1，需允许 TCP 回环和 Unix socket。缺少许可或监听失败均退出非零。默认 Node 套件保留依赖 `pino` 的旧测试，协作 mock 子集可独立离线运行。`go test -race` 在测试运行时检测数据竞争。它不提供静态结论或覆盖率门槛。历史独立证据以[仓库说明](../../README.md)的范围为准。

## 静态约束以可执行规则为准

**规范要求通过。** 应用现有命令时须满足其实际约束。Go 构建和 Go 测试使用 `-mod=readonly`，禁止命令自动修改 `go.mod`。`GOPROXY=off` 和 `GOTOOLCHAIN=local` 限制模块下载和工具链选择。Go 测试未禁用 vet，执行 `npm run test:go` 时会运行工具链默认的 vet 检查子集。

**本轮未执行/既有证据。** 未运行构建、测试或 vet。默认 vet 子集来自 Go 工具链。已新增 GitHub Release 工作流。仓库无 ESLint、golangci-lint、Staticcheck 配置或仓库内检查脚本。当前 `git diff --check` 和人工评审用于文档过程自查。

下列候选均**尚未实施**。维护者在单独的静态检查任务中按风险和可复现性复核。候选进入规则前，需要确定工具、例外和检查范围。欠项见[技术债](../exec-plans/tech-debt-tracker.md)。

- 查找 `server/`（含 `server/cmd/`）中未处理的 `Close`、`Commit`、`Rollback` 或 `Rename` 错误。评审要区分故意忽略的清理错误。仓库没有 errcheck。
- 查找 `server/` 中用 `fmt.Sprintf` 或字符串拼接构造并传入数据库接口的 SQL。复核时区分固定内部片段和含动态值的拼接。
- 查找 `local/` 和 `tests/integration/` 的 `eval`、`new Function` 和 `child_process`。候选允许列表需审查 [`controlled-host.mjs`](../../local/controlled-host.mjs#L51-L67)、[`local.test.mjs`](../../local/local.test.mjs#L1-L5) 和 [`logging.test.mjs`](../../local/logging.test.mjs#L1-L5) 的既有子进程用途。
- 查找供导入的库模块顶层监听、打开数据库、调用 `process.exit` 或启动模型的路径。排除受 `import.meta.main` 保护的入口分支和测试文件。

## 组件层验收聚焦接口用例

**规范要求通过。** 本轮定义的组件层要求只含接口测试。获准执行时，适用用例须通过。逐项核对前置条件、可观察响应、状态和副作用。验收记录须说明用的是实际实现、合成替身还是契约断言。

**本轮未执行/既有证据。** 本轮未运行接口用例，也未改测试源码。现有源码与测试断言见[接口用例](interface-cases/cases.md)。其中 `fake` 及模拟协议帧的证据限于各自测试边界。真实模型、端到端、生产接入和 Compose 运行不在本轮验证范围。

命令、工具链、接口或证据边界变化时，变更作者同步本页和用例。独立评审者核对实际执行记录与适用条件。

## 工作台 W1–W3

**已实施。** 工作台是独立原生 ESM 页面，页面入口有 document 守卫，可在 Node 导入纯逻辑。
从仓库根目录执行以下自检。

```sh
node --check web/workbench.js
node --test --test-isolation=none web/workbench.test.mjs
GOPROXY=off GOTOOLCHAIN=local GOCACHE=/tmp/connie-web-mvp-gocache go test -race -count=1 -mod=readonly ./web
```

**L1 离线验证。** Node 用 mock fetch 核对 hash 与返回导航、旧项目响应抑制、用户态端点、
审批幂等与失败状态、鉴权和凭证隔离。Go 使用进程内 HTTP 测试验证静态文件允许列表、
安全头和观察页兼容。见[工作台用例](interface-cases/cases.md#g-工作台真实数据与离线状态机)。

**L2 与浏览器真机未验证。** 测试不启动真实模型或浏览器，不核证设备上的版式、
焦点、动效、辅助技术或真实 Codex 执行。

## 冷启动验收

运行 `node --test tests/integration/install-script.test.mjs` 验证归档选择、SHA-256 拒绝、两种本地安装参数、WSL 续装校验及发布资产契约。GitHub CI 用显式测试开关访问本地 HTTP 服务。非 CI 沙箱拒绝回环监听时用 curl 替身提供合成下载。Shell 和可用的 PowerShell 分别验证远程地址拒绝规则，Windows/WSL 冷启动和启动器需在对应宿主验收。

运行 `node --test --test-isolation=none local/manage.test.mjs` 验证参数、脱敏、权限、PID 和 Skill。运行 `CONNIE_RELEASE_DIR=/absolute/version-directory node --test --test-isolation=none tests/integration/cold-start.test.mjs` 验证完整安装版本。制品测试需要回环 TCP 与 Unix socket，在独立家目录运行，命令的 `PATH` 仅含 Node 及注入的测试替身。见[当前验证记录](../exec-plans/connie-cold-start-20261126.md)。

阶段 2A 的失败注入包含单端重启、Outbox 隔离、宿主投递及超大工作扫描。进程内 Go HTTP 与 Node 宿主替身套件可分别验证协议和本地处理，跨进程组合由 `CONNIE_TEST_LOOPBACK=1 npm run test:l1:http` 验收。测试名与断言见[协作阶段 2A](interface-cases/cases.md#协作阶段-2a)。

## 阶段 2B 宿主验收

```sh
npm run test:go
npm test
node --test --test-isolation=none web/workbench.test.mjs local/manage.test.mjs local/codex-capabilities.test.mjs
CONNIE_TEST_LOOPBACK=1 npm run test:l1:http
for target in darwin/amd64 darwin/arm64 linux/amd64 linux/arm64; do
  GOCACHE="$PWD/.gocache" scripts/build-release.sh "$target" 0.1.0-2b ./tmp/releases
done
```

安装本平台归档后，用 `CONNIE_RELEASE_DIR=/absolute/version-dir node --test --test-isolation=none tests/integration/cold-start.test.mjs` 验证 `./connie`。在发行版本目录运行下述 L2 命令。先按 README 准备独立的 Connie 状态目录并分别登录两份 Codex 配置。停止该实例，启动可接管的桌面终端或已有用户客户端的 tmux 后，再运行。

```sh
CONNIE_HOME=/absolute/private-l2-state CONNIE_L2_SMOKE=1 npm run test:l2:real
CONNIE_HOME=/absolute/private-l2-state CONNIE_L2_SMOKE=1 npm run test:l2:real -- --case server-only-restart
```

脚本使用专用状态目录及本次创建的临时工作区。按输出在首个 Worker 窗口输入 `start`，在工作台核对并批准指定申请，在新窗口输入 `delegate`。脚本核查真实认领、终态与结果摘要、消息回执及 Router 关联回复，然后停止实例。缺少显式许可、登录、终端或回环监听时标记跳过，退出码 77。单端重启场景在真实 Worker 回合运行时重启本次启动的 Server，核对新代次、Daemon PID、Router 与 Worker 原生宿主身份、认领对账、Worker 重签和启动次数，再等待原任务的双完成。它仍需宿主实机验收。Router 的 exec 兼容模式、人工接管并发和四目标平台冷启动仍按原独立验收门禁复核。

## 已有会话自主协作验证

Go 协作用例覆盖成员代次、受控门禁、任务认领和自报。Node 协作用例注入私有 IPC 与 HTTP 传输，检查同目录双会话、绑定权限、路径边界与断线恢复。工作台用例核对模式、名称、安全文本和自报投影。跨进程场景通过 `CONNIE_TEST_LOOPBACK=1 node tests/integration/http-l1.mjs` 检查真实 Go HTTP 和私有 Unix socket，执行宿主使用 mock。真实桌面 Skill 加载、普通终端和浏览器另行验收。

Stage A 可用 `CONNIE_BIN=/absolute/connie` 指定候选。将它与 `CONNIE_TEST_LOOPBACK=1` 一并传给 HTTP L1 或冷启动测试入口。HTTP L1 未指定二进制时离线构建 `./server/cmd/connie`。冷启动候选使用过渡 Node Daemon，默认从测试所在源码树加载 Node 文件和锁定依赖，也可用 `CONNIE_RELEASE_DIR` 指定含同版本过渡入口的安装目录。
