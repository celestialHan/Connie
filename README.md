# Connie

所有命令都必须从仓库根目录运行。根目录是包含本 `README.md`、`package.json`、`go.mod` 和 `compose.yaml` 的目录。

Run every command from the repository root. It is the directory containing this `README.md`, `package.json`, `go.mod`, and `compose.yaml`.

`server/` 提供 Go 任务 HTTP 接口和 SQLite 持久化。`server/feishu.go` 是飞书集成源码，生产飞书链路未接通。`local/` 包含 Node 守护进程、受控 stdio 宿主和协议适配器。

`server/` provides the Go task HTTP API and SQLite persistence. `server/feishu.go` contains Feishu integration source. The production Feishu path is disconnected. `local/` contains the Node daemon, controlled stdio host, and protocol adapter.

`contracts/` 和 `fixtures/` 提供模式和合成测试数据。`integration/` 包含契约测试和暂不运行的 HTTP L1 占位程序。`web/` 包含观察界面源码，生产链路未接通。`deploy/` 和 `compose.yaml` 包含模拟部署或打包文件，仅做过静态审阅。

`contracts/` and `fixtures/` provide schemas and synthetic test data. `integration/` contains contract tests and a blocked HTTP L1 placeholder. `web/` contains observer UI source. The production path is disconnected. `deploy/` and `compose.yaml` contain mock deployment or packaging files reviewed only statically.

## 模拟 Compose 部署 / Mock Compose deployment

`compose.yaml` 将 Go 服务配置为以 UID 65532 在内部网络运行，不发布宿主机端口。同一网络上的测试客户端使用 `http://server:8080`。只读示例配置中的令牌是测试占位值。模拟配置禁用真实外发，模拟发送器只在 SQLite 中记录配置的结果。

`compose.yaml` configures the Go server to run as UID 65532 on an internal network with no published host port. A test client on that network uses `http://server:8080`. The read-only example config uses dummy fixture tokens. The mock disables real outbound delivery. The mock sender only records the configured outcome in SQLite.

重启时保留 `sqlite` 和 `artifacts` 命名卷。容器根目录只读，`/tmp` 是可写的 tmpfs。`deploy/Dockerfile` 使用 `65532:65532` 运行，并以该 UID 和 GID 初始化挂载目录的属主。已有卷或恢复的卷必须允许该 UID 和 GID 写入。保留完整的 SQLite 目录，让 SQLite 管理附属文件。

Keep the `sqlite` and `artifacts` named volumes across restarts. The container root is read-only, and `/tmp` is a writable tmpfs. `deploy/Dockerfile` runs as `65532:65532` and sets that ownership on the initial mount directories. Existing or restored volumes must be writable by that UID and GID. Keep the SQLite directory intact so SQLite can manage its companion files.

镜像构建需要本地 `vendor/` 和本地可用的基础镜像。以下命令用本地模块缓存准备 `vendor/`。`GOCACHE` 指向当前仓库根目录下的缓存，因为旧的绝对路径指向另一个检出目录。

The image build requires a local `vendor/` tree and locally available base images. The following command prepares `vendor/` from the local module cache. `GOCACHE` points to a cache under this repository root because the old absolute path referred to a different checkout.

```sh
GOPROXY=off GOTOOLCHAIN=local GOCACHE="$PWD/.gocache" go mod vendor
```

### 启动和重启诊断 / Startup and restart diagnostics

Compose 配置使用 Docker 的 `json-file` 驱动收集标准输出和标准错误，单个日志达到 10 MB 时轮转，每个容器最多保留三个文件。应用向标准错误写入结构化 JSON。同一容器重启时保留日志。替换容器会创建新的日志流，与 SQLite 和制品卷独立。

The Compose config uses Docker's `json-file` driver to capture stdout and stderr, rotate at 10 MB, and keep up to three files per container. The application writes structured JSON to stderr. Logs persist across restarts of the same container. Replacing the container creates a new log stream independent of the SQLite and artifact volumes.

获准部署后，按以下步骤检查服务。

After an authorized deployment, check the service as follows.

1. 运行 `docker compose logs --tail=100 server`。查找 `server.starting`、`sqlite.ready`、`server.ready` 和 `http.listening`。

   Run `docker compose logs --tail=100 server`. Look for `server.starting`, `sqlite.ready`, `server.ready`, and `http.listening`.
2. 使用已有存储重启时，查找 `server.restarted`。如果服务重放已提交的结果，检查 `reply.replay_suppressed`。

   On restart with existing storage, look for `server.restarted`. If the server replays a committed result, check for `reply.replay_suppressed`.
3. 启动失败时，检查 `server.start_failed` 或 `process.failed`，并核对配置文件的读取权限和卷的属主。

   On startup failure, check `server.start_failed` or `process.failed`, then verify config readability and volume ownership.
4. 服务启动后，从内部网络发出 `GET /healthz`。

   After startup, send `GET /healthz` from the internal network.

Docker Compose 配置校验、镜像构建、容器启动、日志轮转和卷权限均未验证。配置和注释不能证明系统已具备生产运行条件。

Docker Compose validation, image builds, container startup, log rotation, and volume permissions remain unverified. Configuration and comments do not establish production readiness.

## 离线检查 / Offline checks

独立测试人员在此源码上记录了以下结果。本次文档编辑未重跑检查。

An independent tester recorded the following results on this source. This documentation edit does not rerun the checks.

| 检查 / Check | 结果 / Result |
| --- | --- |
| Go 构建 / Go build | 退出码 0 / Exit 0 |
| `go test -race -mod=readonly ./server/...` | 34 个顶层测试和 27 个子测试通过 / 34 top-level tests and 27 subtests passed |
| `integration/contract-test.mjs` | 12 项通过，0 项失败 / 12 passed, 0 failed |
| `env -u CONNIE_TEST_LOOPBACK -u NODE_OPTIONS node --test --test-isolation=none local/local.test.mjs` | 34/34 通过，退出码 0 / 34/34 passed, exit 0 |
| `env -u CONNIE_TEST_LOOPBACK -u NODE_OPTIONS node --test --test-isolation=none local/app-server-adapter.test.mjs` | 14/14 通过，退出码 0 / 14/14 passed, exit 0 |

报告路径如下。根目录回归记录时间为 2026-11-23 23:21:06 至 23:21:28（Asia/Shanghai）。

The report paths follow. The root regression was recorded on 2026-11-23 from 23:21:06 to 23:21:28 (Asia/Shanghai).

- `/workspace/tester-out/basic-unit-gate-20261123-A0U0zS/REPORT.md`
- `/workspace/tester-out/unit-root-regression-20261123-oYrXVm/REPORT.md`

仓库提供 `npm test` 和 `npm run test:go`。默认 Node 套件清除 `CONNIE_TEST_LOOPBACK`，使用显式文件列表，包括 `local/logging.test.mjs`，不包括适配器测试。Go 套件使用只读模块模式和真实 SQLite 驱动。`integration/http-l1.mjs` 是需要另行授权的双进程测试占位程序，不属于这两个套件。

The repository provides `npm test` and `npm run test:go`. The default Node suite clears `CONNIE_TEST_LOOPBACK` and uses an explicit file list that includes `local/logging.test.mjs` and excludes the adapter test. The Go suite uses readonly module mode and the real SQLite driver. `integration/http-l1.mjs` is a placeholder for a separately authorized two-process test outside both suites.

独立验证未运行 `local/logging.test.mjs`、默认完整的 `npm test` 套件、监听、真实模型或端到端测试。获准宿主机尚未执行受控原生冒烟测试。

Independent verification did not run `local/logging.test.mjs`, the full default `npm test` suite, a listener, a real model, or end-to-end tests. The controlled native smoke has yet to run on an authorized host.

## 单次受控原生冒烟测试 / One controlled native smoke test

`local/core-smoke.mjs` 在私有的 `$RUN` 下准备合成派发请求和测试数据注册表。固定指令见下面的 `instruction` 字段。审批记录 2026-11-23 用户对 Connie MVP 冒烟测试的委托，绑定派发请求的确切字节，仅适用于该合成用例。

`local/core-smoke.mjs` prepares a synthetic dispatch and fixture registry under the private `$RUN`. The `instruction` field below contains the fixed instruction. The approval records the user's 2026-11-23 delegation for the Connie MVP smoke, binds the exact dispatch bytes, and applies only to this synthetic fixture.

宿主继承已安装 CLI 的常规环境，由 CLI 使用现有认证。私有 stdio 无需专用 Codex 主目录或重新登录。子进程使用独立管道和空的私有工作目录。宿主不做 TUI 发现、不重连、不重启。保留永久运行标记 `$RUN/run-claimed.json`。

The host inherits the installed CLI's ordinary environment and lets the CLI resolve its existing authentication. Private stdio requires no dedicated Codex home or new login. The child uses separate pipes and an empty private working directory. The host does not discover a TUI, reconnect, or restart. Keep the permanent run claim at `$RUN/run-claimed.json`.

CLI 参数只表达请求。宿主检查可执行文件路径。`initialize` 建立连接，宿主核对带标记的响应和版本。在发送 `turn/start` 前，宿主检查新的 `thread/start` 响应，要求审批策略为 `never`、沙箱类型为 `readOnly`、网络访问为 false（包括模式默认值），且工作目录与宿主管理的目录完全一致。该轮继承已核对的策略。

CLI arguments express requests. The host checks the executable path. `initialize` establishes the connection, and the host checks the tagged reply and version. Before sending `turn/start`, the host checks a new `thread/start` reply for approval policy `never`, sandbox type `readOnly`, network access false (including the schema default), and the exact working directory owned by the host. The turn inherits the checked policy.

只读模式仍可允许文件读取，不能证明工具或外部副作用已禁用。固定指令要求模型不使用工具、不读取文件。宿主发现超出范围的条目或工具活动时会关闭连接，并判定冒烟测试失败。监控无法撤销副作用。

Read-only mode can allow file reads and does not prove that tools or external side effects are disabled. The fixed instruction asks the model to refrain from using tools and reading files. If the host observes out-of-scope item or tool activity, it closes the connection and fails the smoke. Monitoring cannot undo side effects.

仅在获准宿主机上执行以下步骤。宿主机需要指定版本的 Codex CLI、现有 CLI 认证和模型访问权限、支持 `node:sqlite` 的 Node、现有依赖、本地 Go 工具链和模块缓存，以及监听回环地址和启动私有 stdio 子进程的权限。只运行一次，保留原有沙箱和运行标记，遇到第一个错误就停止。

Follow these steps only on an authorized host. The host needs the tagged Codex CLI, existing CLI authentication and model access, Node with `node:sqlite`, existing dependencies, a local Go toolchain and module cache, and permission to listen on loopback and start the private stdio child. Run once, keep the original sandbox and run claim, and stop at the first error.

1. 从仓库根目录启动。旧的绝对工作目录指向另一个检出目录。`$ROOT` 用于隔离本次运行的缓存和输出。

   Start from the repository root. The old absolute working directory referred to a different checkout. `$ROOT` isolates the cache and output for this run.

   ```sh
   umask 077
   set -o noclobber
   ROOT=$(mktemp -d /tmp/connie-core.XXXXXXXX)
   RUN="$ROOT/run"
   GOPROXY=off GOTOOLCHAIN=local GOFLAGS=-mod=readonly GOCACHE="$ROOT/gocache" \
     go build -buildvcs=false -o "$ROOT/connie-server" ./server/cmd/connie-server
   node local/core-smoke.mjs prepare "$RUN"
   "$ROOT/connie-server" -listen 127.0.0.1:18765 \
     -db "$RUN/go.sqlite" -artifacts "$RUN/go-artifacts" -config "$RUN/server.json" \
     >"$ROOT/go.stdout" 2>"$ROOT/go.stderr" &
   GO_PID=$!
   trap 'kill "$GO_PID" 2>/dev/null; wait "$GO_PID" 2>/dev/null' EXIT
   ```

2. 等待 `http.listening`。审查生成的派发请求，将以下字段写入权限为 `0600` 的普通文件 `$RUN/approval.json`。使用 `prepare` 输出的摘要。将 `expires_at` 设为未来 180 秒以内的 Unix 毫秒时间戳。审批文件须保持私有。

   Wait for `http.listening`. Review the prepared dispatch and write the following fields to `$RUN/approval.json` as a regular file with mode `0600`. Use the digest reported by `prepare`. Set `expires_at` to a Unix timestamp in milliseconds within the next 180 seconds. Keep the approval file private.

   ```json
   {
     "version": "0.171.0",
     "server": "http://127.0.0.1:18765",
     "binary": "/absolute/canonical/path/to/codex",
     "dispatch_sha256": "<prepared dispatch digest>",
     "delegation_ref": "2026-11-23 user-authorized Connie MVP synthetic smoke",
     "instruction": "Reply with the single word CONNIE. Do not use tools or read files.",
     "expires_at": 0,
     "model_use": "synthetic-smoke-one-new-turn"
   }
   ```

3. 在审批有效期内运行受控测试。

   Run the controlled test before the approval expires.

   ```sh
   timeout --signal=TERM --kill-after=20s 180s \
     node local/core-smoke.mjs run "$RUN" "$RUN/approval.json" \
     >"$ROOT/core.stdout" 2>"$ROOT/core.stderr"
   ```

4. 检查原生记录、本地持久化出站队列和 Go HTTP 读回结果。三处的最终代理消息文本都必须精确匹配 `CONNIE`，线程、轮次、结果序号和幂等键也必须一致。

   Check the native fact, durable local outbox result, and Go HTTP readback. The final agent-message text must match `CONNIE` exactly in all three, and the thread, turn, result sequence, and idempotency key must agree.

适配器将文本限制在 4 KiB，并按返回的轮次 ID 匹配早到的证据。只有完成状态而无捕获文本时，结果仍未确定。日志证据包含匹配断言和加盐标识符。结果摘要包含实际回复文本。将 Go 和 Node 各自的 SQLite 数据库、请求文件和配置文件保持私有。原生制品按设计保持 `not_connected`。

The adapter limits text to 4 KiB and matches early evidence against the returned turn ID. A completion status without captured text leaves the result unresolved. Evidence output contains the match assertion and salted identifiers. The result summary contains the actual reply text. Keep the separate Go and Node SQLite databases, request files, and config files private. Native artifacts remain `not_connected` by design.

日志在发送结果不明确时保留启动记录，并分别记录中断确认和终止证据。受控测试使用合成测试入口和来源注册，设计上发起一次真实 Codex 模型轮次。

The journal retains start claims after ambiguous sends and tracks interrupt acknowledgement separately from terminal evidence. The controlled test uses synthetic fixture ingress and source registration and is designed to start one real Codex model turn.
