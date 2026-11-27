# Router 本地协作 MVP

## 实施范围

协作空间关联一个 Router 会话及多个可见 Worker。Server 保存任务、认领与 spawn 审批，Daemon 维护会话绑定、单通道队列和出站回执。CLI 分别用用户、Worker、Router 凭据调用各自接口。创建→挂载→唤醒走 HTTP，能力位为 `ws_wakeup=false`、`http_fallback=true`。原 `/v1/poll` 模拟链路仍可使用。观察页尚未接入 Router 进度。

| 切片 | 已实现 | 验证边界 |
| --- | --- | --- |
| S1 与唤醒回修 | [Server 处理器](../../server/collab.go)、[SQLite 迁移](../../server/collab_store.go)、[路由](../../server/collab_http.go)、[协作契约](../../contracts/collab-v1/index.schema.json)。认证、认领、审批、已验证停止与显式续接。 | Go Server L1 使用 httptest、临时 SQLite 和假时钟。spawn 超时由 `server/collab_test.go` 的假时钟测试覆盖。 |
| S2 与用户控制通道回修 | [协作 Daemon](../../local/collab-daemon.mjs)、[本地存储](../../local/store.mjs)、[控制通道](../../local/daemon-control.mjs)、[Router 宿主](../../local/router-runtime.mjs)、[会话桥](../../local/worker-session.mjs)、[执行队列](../../local/worker-queue.mjs)。 | 进程内 L1 使用宿主替身及 HTTP 请求处理器，覆盖挂载、恢复、介入、凭据注入与单次启动。 |
| S3 | [CLI 入口](../../local/cli.mjs)、[角色命令](../../local/collab-cli.mjs)、[薄 Skill](../../skills/collab/SKILL.md)。 | L1 使用真实 CLI 函数与注入传输。Daemon 生命周期依赖已配置的宿主模块。Worker 凭据转换及新 Worker 的发现依赖可信会话上下文。 |
| S4 | [默认脚本](../../package.json)、[离线契约](../../tests/integration/contract-test.mjs)、[双进程 harness](../../tests/integration/http-l1.mjs)、[L2 冒烟入口](../../local/collab-smoke.mjs)。 | 离线检查已跑。双进程 harness 在本沙箱监听返回 `EPERM`，等待宿主复跑。L2 真实 Codex 未验证。 |

## 持久化与恢复

Server 在原有 SQLite 上增量建表。认领记录约束启动资格，spawn 审批与启动状态分开，Daemon 在启动之前保存本地记录。Daemon 通过出站回执表补报，状态不明时保留 `unknown`。用户可通过本机认证通道查看状态和请求介入。取消 ACK 保持执行占用，匹配的停止证据才能释放通道。

## 验证入口和结果

- `node --test --test-isolation=none local/collab.test.mjs local/collab-cli.test.mjs local/app-server-adapter.test.mjs`。33 项离线 L1 mock 通过。
- `node tests/integration/contract-test.mjs`。13 项离线契约断言通过。
- `npm test`。46 项通过，`local/local.test.mjs` 与 `local/logging.test.mjs` 因环境缺少 `pino` 无法加载，命令退出 1。
- `npm run test:go` 使用 `GOPROXY=off GOTOOLCHAIN=local` 和 `-race -mod=readonly`。退出 0。离线 Go Server 构建退出 0。新增或改动的三个 JS 文件逐一通过 `node --check`。
- `CONNIE_TEST_LOOPBACK=1 npm run test:l1:http`。验收项包括真实 Go Server 与 Node Daemon、CLI 角色路由、临时数据库、pending/拒绝/批准及重启。两侧的执行宿主使用替身。当前沙箱的 TCP 回环监听返回 `EPERM`，尚无双进程通过证据。Unix socket 在该沙箱也可能受限，宿主需允许两种监听。此入口不修改生产时钟。
- `node local/collab-smoke.mjs --help` 退出 0。默认入口在未设置 `CONNIE_L2_SMOKE=1` 时拒绝执行并退出 1。真实 L2 另需独立已授权的 Router 家目录、真实 Worker 会话及显式许可。本轮只检查帮助与拒绝门禁。
