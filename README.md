# Connie

## 你可以跟踪任务从授权到写回 / You can track a task from authorization to writeback

Connie 面向需要在受控执行端委派任务并核对结果的开发者和运维人员。你授权任务后，服务端按授权和目标派发。执行端记录与任务匹配的执行证据。服务端接收结果并写回原请求对应的位置。请求已受理只表示任务进入流程。执行成功需要匹配的证据。见[产品目标与现状](docs/PRODUCT_SENSE.md)。

Connie is for developers and operators who delegate tasks to a controlled executor and need to verify the results. After you authorize a task, the server dispatches it according to that authorization and target. The executor records evidence tied to the task. The server receives the result and writes it back to the location associated with the original request. Acceptance only means the task has entered the workflow. Execution success requires matching evidence. See [product goals and current state](docs/PRODUCT_SENSE.md).

## 当前源码提供本地模拟链路 / The current source provides a local mock workflow

你可以从源码准备并运行本地模拟。当前没有正式安装发行版、已发布的 npm 包或 Docker 镜像、一键安装器或托管服务。[`compose.yaml`](compose.yaml) 只用于模拟部署，已做静态审阅，运行未验证。

You can prepare and run the local mock from source. There is no formal installation release, published npm package or Docker image, one-click installer, or hosted service. [`compose.yaml`](compose.yaml) is for mock deployment. It has received static review, and its runtime remains unverified.

| 目录或文件 / Directory or file | 职责 / Role |
| --- | --- |
| [`server/`](server/) | Go 任务 HTTP 接口和 SQLite 持久化。<br>Go task HTTP API and SQLite persistence. |
| [`local/`](local/) | Node 守护进程、受控 stdio 宿主和协议适配器。<br>Node daemon, controlled stdio host, and protocol adapter. |
| [`contracts/`](contracts/) | 共享协议与响应模式。<br>Shared protocol and response schemas. |
| [`tests/`](tests/) | 跨组件验证与合成样例。<br>Cross-component verification and synthetic fixtures. |
| [`web/`](web/) | 观察界面源码。<br>Observer UI source. |
| [`Dockerfile`](Dockerfile)、[`.dockerignore`](.dockerignore)、[`compose.yaml`](compose.yaml) | 从仓库根目录构建模拟部署镜像。离线构建需要预先准备 `vendor/`。<br>Build the mock deployment image from the repository root. The offline build requires a prepared `vendor/` tree. |

生产飞书链路和观察界面的生产来源尚未接通。当前 Go 可执行文件未注入观察策略。原生制品按设计保持 `not_connected`。模拟配置禁用真实外发。模拟发送器只在 SQLite 中记录配置的结果。见[观察说明](server/OBSERVER.md)和[模拟传输](docs/design-docs/transport.md)。

The production Feishu path and the observer's production source are disconnected. The current Go executable injects no observer policy. Native artifacts remain `not_connected` by design. The mock configuration disables real outbound delivery. The mock sender only records the configured outcome in SQLite. See the [observer notes](server/OBSERVER.md) and [mock transport](docs/design-docs/transport.md).

## 你从仓库根目录准备源码 / Prepare the source from the repository root

以下步骤以现有检出为起点。每个终端都在仓库根目录执行命令。[`go.mod`](go.mod) 声明 Go `1.26.0` 和 `modernc.org/sqlite`。[`package.json`](package.json) 和 [`package-lock.json`](package-lock.json) 只声明 `pino` `10.4.0` 为直接依赖。Node 需要支持 `node:sqlite` 和 CLI 入口使用的 `import.meta.main`。仓库未声明 Node 最低版本。

These steps start from an existing checkout. Run commands from the repository root in each terminal. [`go.mod`](go.mod) declares Go `1.26.0` and `modernc.org/sqlite`. [`package.json`](package.json) and [`package-lock.json`](package-lock.json) declare `pino` `10.4.0` as the only direct dependency. Node must support `node:sqlite` and the CLI entry point's `import.meta.main`. The repository specifies no minimum Node version.

1. 用锁文件安装 Node 依赖。

   Install Node dependencies from the lockfile.

   ```sh
   npm ci
   ```

2. 创建新的私有运行目录，再复制示例配置。目录已存在时，选一个新的目录并在后续命令中使用它。示例配置中的令牌只是合成测试占位值。请勿放入生产凭据。

   Create a new private run directory and copy the example configuration. If the directory exists, choose a new one and use it in the remaining commands. The tokens in the example configuration are synthetic test placeholders. Keep production credentials out of this configuration.

   ```sh
   (
     umask 077
     mkdir -p ./tmp &&
       mkdir ./tmp/connie-source &&
       cp ./config.example.json ./tmp/connie-source/server.json
   )
   ```

3. 构建 Go 服务。离线设置要求本机已有 Go 工具链和模块缓存。构建参数来自[开发规则](docs/DEVELOPMENT.md)和服务端入口。本次 README 编辑未执行安装或构建。

   Build the Go server. The offline settings require a local Go toolchain and module cache. The build follows the [development rules](docs/DEVELOPMENT.md) and uses the server entry point. This README edit ran neither installation nor the build.

   ```sh
   GOPROXY=off GOTOOLCHAIN=local GOCACHE="$PWD/.gocache" \
     go build -mod=readonly -buildvcs=false \
     -o ./tmp/connie-source/connie-server ./server/cmd/connie-server
   ```

## 本地安装与 macOS 工作台试用 / Local install and macOS workbench trial

从维护者提供的地址检出包含工作台的分支或标签，或解压同一版本的源码归档。已检出的用户从环境检查开始。

~~~sh
printf '仓库 Git URL: '
read -r CONNIE_GIT_URL
printf '包含工作台的分支或标签: '
read -r CONNIE_REF
git clone --branch "$CONNIE_REF" "$CONNIE_GIT_URL" connie
cd connie
~~~

安装 Go 1.26.0 或更新的兼容工具链。Node 需支持 node:sqlite 和 import.meta.main，例如 Node 24.22.1。npm ci 从锁文件安装 pino。离线准备需要预热 Go 模块和 npm 缓存，可用 npm ci --offline。Daemon 和 CLI 直接运行仓库源码。CLI 的 bin 指向 local/cli.mjs，可直接用 node local/cli.mjs，也可把该可执行入口链接为 PATH 上的 connie。

~~~sh
go version
node --input-type=module -e 'await import("node:sqlite"); if (typeof import.meta.main !== "boolean") process.exit(1)'
npm ci
~~~

### L1 离线验证环境下的 mock 试用

以下步骤使用真实 Go Server、Node Daemon 和仓库的 [L1 mock 宿主](tests/integration/http-l1-daemon.mjs)。该宿主生成合成会话和启动证据，不启动真实模型。示例凭证均为合成占位值，仅供私有回环试用，请勿替换为生产凭据。完整浏览器试用属于 **L2 与浏览器真机未验证**。

**终端 A · 配置并启动 Server。** 从检出根目录执行。模块已缓存时可给构建命令加 GOPROXY=off。短运行路径为 macOS Unix socket 留出空间。

~~~sh
umask 077
export CONNIE_REPO="$(pwd -P)"
CONNIE_RUN="$(mktemp -d /tmp/connie-wb.XXXXXX)"
export CONNIE_RUN="$(cd "$CONNIE_RUN" && pwd -P)"
export CONNIE_HOME="$CONNIE_RUN/cli"
export CONNIE_SERVER=http://127.0.0.1:8787
export CONNIE_USER_TOKEN=demo-workbench-user
export CONNIE_TEST_LOOPBACK=1
mkdir "$CONNIE_HOME" "$CONNIE_RUN/project" "$CONNIE_RUN/router-home" "$CONNIE_RUN/router-cwd"

node --input-type=module <<'JS'
import { createHash } from 'node:crypto';
import { writeFileSync } from 'node:fs';
import { join } from 'node:path';
const keys = ['CONNIE_REPO', 'CONNIE_RUN', 'CONNIE_HOME', 'CONNIE_SERVER', 'CONNIE_USER_TOKEN', 'CONNIE_TEST_LOOPBACK'];
const { CONNIE_RUN, CONNIE_HOME, CONNIE_USER_TOKEN } = process.env;
const hash = token => createHash('sha256').update(token).digest('hex');
const control = 'demo-workbench-control';
const cwd = join(CONNIE_RUN, 'project');
const scope = { directories: [cwd], actions: ['edit'] };
writeFileSync(join(CONNIE_RUN, 'server.json'), JSON.stringify({
  mock: true, fixture_bearer: 'demo-workbench-fixture',
  executors: [], mock_sources: [], artifact_media_types: ['text/plain'],
  collab_credentials: [
    { bearer_hash: hash(CONNIE_USER_TOKEN), role: 'user', subject: 'local-user' },
    { bearer_hash: hash(control), role: 'daemon', subject: 'demo-controller', daemon_id: 'daemon', owner_id: 'local-user', scope },
  ],
}));
writeFileSync(join(CONNIE_HOME, 'host.json'), JSON.stringify({
  cwd, scope, control, proof: 'demo-workbench-session-proof',
  routerHome: join(CONNIE_RUN, 'router-home'), routerCwd: join(CONNIE_RUN, 'router-cwd'),
}));
const quote = value => "'" + value.replaceAll("'", "'\"'\"'") + "'";
writeFileSync(join(CONNIE_RUN, 'env.sh'), keys.map(key => 'export ' + key + '=' + quote(process.env[key])).join('\n') + '\n');
JS

go build -mod=readonly -o "$CONNIE_RUN/connie-server" ./server/cmd/connie-server
printf '在终端 B、C 先执行：. "%s/env.sh"\n' "$CONNIE_RUN"
"$CONNIE_RUN/connie-server" -listen 127.0.0.1:8787 \
  -db "$CONNIE_RUN/server.db" -artifacts "$CONNIE_RUN/artifacts" -config "$CONNIE_RUN/server.json"
~~~

**终端 B · 登录并启动 Daemon。** 先执行终端 A 打印的环境加载命令。mock 宿主由当前 Node 进程持有 IPC，以下包装调用真实的 daemon start / daemon stop，并定期推进一轮。

~~~sh
cd "$CONNIE_REPO"
node local/cli.mjs login --json
node --input-type=module <<'JS'
import { setTimeout as delay } from 'node:timers/promises';
import { runCLI } from './local/cli.mjs';
import * as host from './tests/integration/http-l1-daemon.mjs';

const stop = new AbortController();
for (const signal of ['SIGINT', 'SIGTERM']) process.once(signal, () => stop.abort());
const cli = args => runCLI([...args, '--json'], process.env, undefined, undefined, { daemonHost: host });
if (await cli(['daemon', 'start'])) process.exitCode = 1;
else {
  try {
    while (!stop.signal.aborted) {
      await host.daemonRPC({ op: 'tick' });
      await delay(750, undefined, { signal: stop.signal });
    }
  } catch (error) {
    if (!stop.signal.aborted) throw error;
  } finally {
    await cli(['daemon', 'stop']);
  }
}
JS
~~~

**浏览器 · 工作台。** 打开 http://127.0.0.1:8787/workbench/，页面直接读取本机 `local-user` 的项目和待审批项。观察页 `/observe/` 使用独立认证。

**终端 C · 发起协同并提出启动申请。** 同样先加载终端 A 打印的环境文件。以下包装为实际的 collab start --goal 提供 L1 合成绑定证明，随后由 mock Router 创建真实 Server 审批记录。角色凭证留在当前包装进程和 mock 宿主的私有运行目录。

~~~sh
cd "$CONNIE_REPO"
node --input-type=module <<'JS'
import { randomUUID } from 'node:crypto';
import { readFile } from 'node:fs/promises';
import { join } from 'node:path';
import { setTimeout as delay } from 'node:timers/promises';
import { runCLI } from './local/cli.mjs';
import { callUserControl } from './local/daemon-control.mjs';

const { CONNIE_HOME, CONNIE_RUN, CONNIE_SERVER, CONNIE_USER_TOKEN } = process.env;
const read = async file => JSON.parse(await readFile(file, 'utf8'));
const { cwd, scope, proof, control } = await read(join(CONNIE_HOME, 'host.json'));
const { connectionFile } = await read(join(CONNIE_HOME, 'daemon.json'));
const connection = await read(connectionFile);
const request_id = randomUUID();
const session_id = 'mock-terminal';
const grant = await fetch(CONNIE_SERVER + '/v1/collab/tokens', {
  method: 'POST',
  headers: { Authorization: 'Bearer ' + control, 'Content-Type': 'application/json' },
  body: JSON.stringify({ request_id: randomUUID(), role: 'worker', session_id, cwd, scope, create_request: request_id }),
});
if (!grant.ok) throw new Error('mock Worker 准备失败，HTTP ' + grant.status);
const env = { CONNIE_SERVER, CONNIE_ROLE_HOME: join(CONNIE_RUN, 'worker-state'), CONNIE_WORKER_TOKEN: (await grant.json()).token };
const session = () => ({ request_id, session_id, scope, proof, control: async command => {
  const attached = await callUserControl(connection, CONNIE_USER_TOKEN, command);
  Object.assign(env, await read(join(CONNIE_HOME, 'worker-env.json')));
  return attached;
} });
const start = await runCLI(['collab', 'start', '--goal', '工作台试用：检查合成项目', '--json'],
  env, undefined, undefined, { session });
if (start) process.exit(start);

const deadline = Date.now() + 10000;
let router;
while (Date.now() < deadline) {
  try {
    const candidate = await read(join(CONNIE_HOME, 'router-env.json'));
    if (candidate.CONNIE_SPACE_ID === env.CONNIE_SPACE_ID) {
      const check = await fetch(CONNIE_SERVER + '/v1/collab/spaces/' + encodeURIComponent(env.CONNIE_SPACE_ID) + '/workers',
        { headers: { Authorization: 'Bearer ' + candidate.CONNIE_ROUTER_TOKEN } });
      await check.body?.cancel();
      if (check.ok) { router = candidate; break; }
    }
  } catch (error) { if (!['ENOENT', 'SyntaxError'].includes(error.code ?? error.name)) throw error; }
  await delay(250);
}
if (!router) throw new Error('等待 mock Router 超时，请检查终端 B');
process.exitCode = await runCLI(['worker', 'spawn', '--role', 'reviewer', '--cwd', cwd,
  '--tool', 'codex', '--reason', '工作台审批试用', '--json'], router);
JS

node local/cli.mjs approvals list --json
~~~

回到工作台点「刷新」，选择刚创建的项目，在会话流核对申请详情后明确点击「批准」或「拒绝」。批准后可点「回查状态」读取 mock 启动证据。也可从 CLI 审批，先把以下变量替换为 approvals list 返回的同一申请的 ID 与绑定摘要，只选一种审批方式。

~~~sh
SPAWN_ID='替换为 spawn_id'
BINDING_HASH='替换为 binding_hash'
node local/cli.mjs approvals approve --binding-hash "$BINDING_HASH" "$SPAWN_ID" --json
# 拒绝时把 approve 换为 reject。
~~~

结束时先用 Ctrl-C 停止终端 B，再停止终端 A。运行目录包含合成凭证与 SQLite 数据，按私有试用数据保管。下方旧 /v1/poll 指南使用独立的模拟入口与凭证。

### L2 与浏览器真机未验证

真实 Codex CLI 需要单独授权、可信的真实会话提供器与 Daemon 宿主，以及经明确授权的独立 Router CODEX_HOME。Router 目录须与用户默认及当前 Codex home 分离。先用 node local/collab-smoke.mjs --help 核对参数。获准后提供 CONNIE_HOME、CONNIE_SERVER、CONNIE_CONNECTION_FILE、CONNIE_SESSION_PROVIDER、CONNIE_L2_ROUTER_HOME，并显式设置 CONNIE_L2_SMOKE=1 才可执行带 --goal 的冒烟入口。

其中 `CONNIE_HOME`、`CONNIE_CONNECTION_FILE`、`CONNIE_SESSION_PROVIDER`、
`CONNIE_L2_ROUTER_HOME` 必须是绝对路径。冒烟入口校验 Router home 的独立性后交给 CLI，
实际 Router home 由可信 Daemon 宿主配置，须与 `CONNIE_L2_ROUTER_HOME` 指向同一目录。
该入口的首次检查点是唤醒受理，真实 Router 轮次、Worker 结果和恢复需分别核验。

## 你可以在回环地址试跑模拟链路 / Try the mock workflow on loopback

仅在你有权监听的主机上执行。选一个空闲的回环端口。如果你更换端口，请同时更改三个命令中的地址。这条试跑路径不启动模型。

Run these steps only on a host where you have permission to listen. Choose a free loopback port. If you change the port, update the address in all three commands. This trial does not start a model.

1. 在第一个终端启动 Go 服务。[`server/cmd/connie-server/main.go`](server/cmd/connie-server/main.go) 要求 `-listen`、`-db`、`-artifacts` 和 `-config`。服务调用 `net.Listen`，成功监听后记录 `http.listening`。

   Start the Go server in the first terminal. [`server/cmd/connie-server/main.go`](server/cmd/connie-server/main.go) requires `-listen`, `-db`, `-artifacts`, and `-config`. The server calls `net.Listen` and logs `http.listening` when it starts listening.

   ```sh
   ./tmp/connie-source/connie-server -listen 127.0.0.1:8080 \
     -db ./tmp/connie-source/server.sqlite \
     -artifacts ./tmp/connie-source/server-artifacts \
     -config ./tmp/connie-source/server.json
   ```

2. 在第二个终端检查公开的 `GET /healthz`。就绪响应是 HTTP 200，正文为 `{"ok":true}`。健康响应只证明服务就绪。见[服务端路由](server/http.go)和[模拟传输](docs/design-docs/transport.md)。

   Check the public `GET /healthz` endpoint in the second terminal. A ready server returns HTTP 200 with `{"ok":true}`. The health response confirms server readiness only. See the [server routes](server/http.go) and [mock transport](docs/design-docs/transport.md).

   ```sh
   curl --fail --include http://127.0.0.1:8080/healthz
   ```

3. 在第二个终端启动 Node 守护进程。将命令中的 `FIXTURE_EXECUTOR_BEARER` 替换为[`config.example.json`](config.example.json) 中 `executors[0].bearer` 的占位值。`pc-1` 和 `codex-1` 是示例配置中的合成标识。`--token` 使用执行端令牌。

   Start the Node daemon in the second terminal. Replace `FIXTURE_EXECUTOR_BEARER` in the command with the placeholder value of `executors[0].bearer` in [`config.example.json`](config.example.json). `pc-1` and `codex-1` are synthetic identifiers from the example configuration. Pass the executor token to `--token`.

   ```sh
   node local/cli.mjs daemon --server http://127.0.0.1:8080 \
     --db ./tmp/connie-source/local.sqlite \
     --artifacts ./tmp/connie-source/local-artifacts \
     --executor-id pc-1 --agent-id codex-1 \
     --token FIXTURE_EXECUTOR_BEARER --adapter fake --once
   ```

   [`local/cli.mjs`](local/cli.mjs) 要求示例中的七个带值选项，且适配器只能是 `fake`。`--once` 完成一轮后退出。省略它时守护进程继续轮询。可选环境变量 `CONNIE_FAKE_OUTCOME` 接受 `succeeded`（默认）、`failed`、`unknown` 或 `hold`。见[模拟传输](docs/design-docs/transport.md)。

   [`local/cli.mjs`](local/cli.mjs) requires the seven options with values shown above and accepts only the `fake` adapter. `--once` exits after one cycle. Omit it to keep polling. The optional `CONNIE_FAKE_OUTCOME` environment variable accepts `succeeded` (default), `failed`, `unknown`, or `hold`. See [mock transport](docs/design-docs/transport.md).

4. 如需核对任务流转，按[模拟传输](docs/design-docs/transport.md)和[示例配置](config.example.json)准备合成输入。示例开启 `confirmation_required`，所以任务必须先获得匹配的确认才能派发。模拟入口和来源记录只供合成测试使用。 按模拟传输说明，用 `POST /fixture/feishu` 提交派发请求，再用 `GET /fixture/tasks/{id}` 读取任务视图。用视图中已保存的 `confirmation.expires_at` 和 `confirmation.binding_hash` 构造匹配的确认，再提交到 `POST /fixture/feishu`。如果第 3 步的 `--once` 守护进程已退出，请在确认后重跑第 3 步的命令，随后读取任务。先在空数据库上运行可选的 `fake --once`，再准备并确认任务，会让任务等到下一轮轮询。这是单轮试跑的顺序问题，不是服务故障。省略 `--once` 时，守护进程持续轮询。

   To check task flow, prepare synthetic input using [mock transport](docs/design-docs/transport.md) and the [example configuration](config.example.json). The example sets `confirmation_required`, so a task needs matching confirmation before dispatch. Mock ingress and source records are for synthetic testing only. Follow the mock transport instructions to submit dispatch with `POST /fixture/feishu`, then fetch the task view with `GET /fixture/tasks/{id}`. Use the saved `confirmation.expires_at` and `confirmation.binding_hash` to construct a matching confirmation and submit it to `POST /fixture/feishu`. If the `--once` daemon from step 3 has exited, rerun that command after confirmation, then read the task. Running the optional `fake --once` on an empty database before preparing and confirming a task leaves the task waiting for the next poll. This is an ordering issue in the single-cycle trial, not a service failure. Omit `--once` to keep polling.

5. 用 SIGINT 或 SIGTERM 停止仍在运行的进程。Go 服务为 `Shutdown` 设置 10 秒期限。Node 守护进程停止轮询并关闭存储。保留两份独立的 SQLite 数据库和两个制品目录。Go 使用 `-db` 和 `-artifacts` 指定的路径。Node 使用 `--db` 和 `--artifacts` 指定的路径。将配置、数据库及其附属文件和制品目录保持私有。

   Send SIGINT or SIGTERM to stop any process still running. The Go server gives `Shutdown` 10 seconds. The Node daemon stops polling and closes its store. Keep both independent SQLite databases and both artifact directories. Go uses the paths passed to `-db` and `-artifacts`. Node uses the paths passed to `--db` and `--artifacts`. Keep the configuration, databases and their companion files, and artifact directories private.

## 你可以按失败点排查 / Diagnose failures at the failing step

- 启动参数缺失、监听失败或配置无法读取或解析时，检查 Go 服务的 `process.failed` 原因。核对四个必填参数、监听地址和配置文件。见[服务端入口](server/cmd/connie-server/main.go)。

  If a required flag is missing, listening fails, or the configuration cannot be read or parsed, check the Go server's `process.failed` reason. Verify the four required flags, the listen address, and the configuration file. See the [server entry point](server/cmd/connie-server/main.go).
- Node 拒绝缺少必填选项、适配器非 `fake`、`--db :memory:` 和格式无效的令牌。模拟入口令牌只能用于模拟入口相关路由。轮询使用执行端令牌。见 [CLI 入口](local/cli.mjs)和[模拟传输](docs/design-docs/transport.md)。

  Node rejects missing required options, adapters other than `fake`, `--db :memory:`, and malformed tokens. The fixture bearer works only on fixture routes. Polling uses the executor bearer. See the [CLI entry point](local/cli.mjs) and [mock transport](docs/design-docs/transport.md).
- 找不到 `node:sqlite` 时，检查 Node 是否提供该模块。找不到 `pino` 时，检查锁文件依赖是否已安装。设置 `GOPROXY=off` 后，如果 Go 报模块不可用，请检查本地模块缓存。见[本地存储](local/store.mjs)、[日志入口](local/logging.mjs)和 [Go 模块清单](go.mod)。

  If `node:sqlite` is missing, check that Node provides the module. If `pino` is missing, check that the lockfile dependencies are installed. If Go reports unavailable modules with `GOPROXY=off`, check the local module cache. See [local storage](local/store.mjs), the [logging entry point](local/logging.mjs), and the [Go module manifest](go.mod).

## 独立证据覆盖本地合成链路 / Independent evidence covers the local synthetic workflow

独立测试记录对应提交 `ad4e8d743e630f417f932033166e46c7a1ef6828` 的源码树 `0c76a4fb3821a6f8ffee46f5ef54abb2a5d24910`。测试人员运行实际的 Go HTTP 服务和带 `--adapter fake --once` 的实际 Node 进程。两端完成本地合成任务链路。健康接口返回 HTTP 200 和 `{"ok":true}`，合成入口或任务读取请求成功。之后，测试人员用同一 SQLite 文件启动新的 Go 服务进程，任务 JSON 和原始字节保持一致。`reply.state` 为 `sent` 是模拟回执。测试未发生真实外发。

The independent test record covers source tree `0c76a4fb3821a6f8ffee46f5ef54abb2a5d24910` at commit `ad4e8d743e630f417f932033166e46c7a1ef6828`. Testers ran a real Go HTTP server and a real Node process with `--adapter fake --once`. The two processes completed a local synthetic task workflow. The health endpoint returned HTTP 200 and `{"ok":true}`, and fixture or task reads succeeded. Testers later started a new Go server process with the same SQLite file. The task JSON and raw bytes matched. A `reply.state` of `sent` is a mock receipt. No real outbound delivery occurred.

该记录覆盖本地模拟和读取恢复。端到端测试、真实模型、app-server 协议、制品字节 HTTP 传输、观察界面和生产使用均未运行。本次 README 编辑未执行安装、构建或运行检查。测试入口见[开发规则](docs/DEVELOPMENT.md)。

The record covers local mock execution and readback after restart. It includes no end-to-end, real model, app-server protocol, artifact-byte HTTP transfer, observer UI, or production runs. This README edit ran no installation, build, or runtime checks. See the [development rules](docs/DEVELOPMENT.md) for test entry points.

## 受控原生冒烟需要单独授权 / The controlled native smoke requires separate authorization

[`local/core-smoke.mjs`](local/core-smoke.mjs) 设计为启动一次真实 Codex 模型轮次。默认源码准备和模拟试跑均不调用它。现有记录显示，获准宿主机尚未执行该测试。

[`local/core-smoke.mjs`](local/core-smoke.mjs) is designed to start one real Codex model turn. The default source preparation and mock trial do not invoke it. The available record shows no run on an authorized host.

1. 仅在单独获准的宿主机上准备这项测试。使用私有的 `$RUN` 和空的私有工作目录。先设置 `umask 077` 和 `set -o noclobber`。

   Prepare this test only on a separately authorized host. Use a private `$RUN` and an empty private working directory. Set `umask 077` and `set -o noclobber` first.

2. 审查合成派发。将批准记录写入权限为 `0600` 的普通文件 `$RUN/approval.json`。批准须绑定派发的确切字节摘要，仅覆盖本次合成用例。将到期时间设为未来 180 秒内的 Unix 毫秒时间戳。使用下方原样指令。

   Review the synthetic dispatch. Write the approval record to the regular file `$RUN/approval.json` with mode `0600`. Bind approval to the digest of the exact dispatch bytes and scope it to this synthetic case. Set expiry to a Unix timestamp in milliseconds within the next 180 seconds. Use the exact instruction below.

   ```text
   Reply with the single word CONNIE. Do not use tools or read files.
   ```

3. 遇到第一个错误就停止。只运行一次，并保留 `$RUN/run-claimed.json`。受控宿主使用私有 stdio。它不发现 TUI、不重连，也不重启子进程。见[受控宿主](local/controlled-host.mjs)。

   Stop at the first error. Run once and keep `$RUN/run-claimed.json`. The controlled host uses private stdio. It does not discover a TUI, reconnect, or restart its child. See the [controlled host](local/controlled-host.mjs).

4. 用 `initialize` 建立连接并核对带标记的响应和版本。在发送 `turn/start` 前，宿主须检查新的 `thread/start` 响应。审批策略须为 `never`，沙箱须为 `readOnly`，网络访问须为 `false`（含模式默认值），且工作目录须与宿主管理的目录完全一致。

   Use `initialize` to establish the connection and check the tagged response and version. Before sending `turn/start`, the host must check a fresh `thread/start` response. It must show approval policy `never`, sandbox type `readOnly`, network access `false` including the schema default, and the exact working directory managed by the host.

   只读模式仍可允许文件读取，无法证明工具已禁用。宿主发现超出范围的条目或工具活动时关闭连接并判定测试失败。监控无法撤销副作用。

   Read-only mode can still allow file reads and does not prove tools are disabled. The host closes the connection and fails the test if it observes an out-of-scope item or tool activity. Monitoring cannot undo side effects.

## 你可以按任务查阅仓库文档 / Find repository documents for your task

开始任务时先读[任务入口](AGENTS.md)，再读[产品目标与现状](docs/PRODUCT_SENSE.md)、[开发规则](docs/DEVELOPMENT.md)、[文档实施计划](docs/exec-plans/completed/context-system-20261124.md)和[技术债记录](docs/exec-plans/tech-debt-tracker.md)。按改动范围查阅[设计索引](docs/design-docs/index.md)。

At the start of a task, read the [task entry point](AGENTS.md), then the [product goals and current state](docs/PRODUCT_SENSE.md), [development rules](docs/DEVELOPMENT.md), [documentation plan](docs/exec-plans/completed/context-system-20261124.md), and [technical debt tracker](docs/exec-plans/tech-debt-tracker.md). Use the [design index](docs/design-docs/index.md) to find references for the scope of your change.


## Router 本地协作

`/v1/collab`、Daemon 与角色 CLI 已实现。旧 `/v1/poll` 模拟链路仍可使用。默认 `npm test` 纳入协作 mock 与适配器测试，并保留依赖 `pino` 的旧测试。编码方宿主已用 `CONNIE_TEST_LOOPBACK=1 npm run test:l1:http` 完成双进程 HTTP L1 复跑，执行宿主使用 mock。真实 Codex CLI L2 与浏览器真机未验证。观察页保持现有范围。工作台试用入口见上文，协作实施与证据见 [Router MVP 执行计划](docs/exec-plans/router-local-mvp.md)。

## 本机冷启动候选 / Managed local startup candidate

有兼容 Node 和完整离线 npm 缓存的构建机可构建统一包。安装者准备 Node 22.5 或更高版本和归档的 SHA256。推荐 Node 24。

A build host with compatible Node and a populated offline npm cache can assemble the release. The user needs Node 22.5 or later and the archive's SHA256. Node 24 is recommended.

```sh
scripts/build-release.sh linux/amd64 0.1.0-rc.1 ./tmp/releases
scripts/install.sh ARCHIVE EXPECTED_SHA256
```

归档根目录的启动器是 `./connie`。安装器输出该启动器的安装路径。把其所在目录加入 `PATH` 后，可用以下管理命令。回环工作台打开后直接读取项目和审批。CLI 用户凭证保存在私有的 `CONNIE_HOME/user.json`。当前 box 未完成完整包的回环实跑。

The archive launcher is `./connie` at the package root. Add the installed launcher's directory to `PATH` to use the commands below. The loopback workbench opens directly. The CLI loads its user credential from private `CONNIE_HOME/user.json`.

```sh
connie up --no-open
connie status --json
connie logs --component all --tail 100
connie doctor --json
connie stop
```

[命令与状态目录 / Commands and state directories](docs/design-docs/cold-start.md) · [验收记录 / Acceptance record](docs/exec-plans/connie-cold-start-20261126.md)

阶段 2A 的协作协议支持独立的摘要和停止证据、Server 单端重启对账、宿主消息回执及工作分页。跨进程验证使用 HTTP L1 的宿主替身。阶段 2B 接入真实 Codex 宿主，实际模型闭环待宿主 L2。见[协议](docs/design-docs/protocol.md#router-协作协议)和[宿主回调](docs/design-docs/router-local-collab.md#阶段-2b-宿主接入点)。

Phase 2A adds independent result and stop evidence, Server-only restart reconciliation, host delivery receipts, and paginated work. HTTP L1 uses test hosts. Phase 2B adds the real local Codex host. L2 model and desktop acceptance are pending.


### 真实宿主与演示模式 / Real and demo hosts

`connie up` 默认使用 `real`。Router 默认用 app-server，也可显式选 `--router-backend exec`。Codex 缺失、能力不匹配、隔离配置未登录或终端不可用时，工作台仍可启动并报告降级。最低候选版本为 `0.165.0`，运行能力仍须通过探测。用 `connie doctor --json` 查看两个隔离配置的探测结果，任一配置登录失败时会报告降级。PATH 上的 Codex 可通过绝对路径 `CONNIE_CODEX_BIN` 覆盖。用单独的 `CONNIE_HOME` 和 `connie up --mock` 启动模拟实例，CLI 与工作台均标记 Mock。

`connie up` defaults to the real host. The Router uses app-server by default and accepts the explicit `--router-backend exec` option. The workbench remains available in degraded mode if the CLI, isolated sign-ins, capabilities, or a supported terminal are unavailable. The minimum candidate version is `0.165.0`, subject to capability checks. `connie doctor --json` reports both profiles and degrades when either isolated sign-in fails. Set `CONNIE_CODEX_BIN` to an absolute executable path to override PATH. Run `connie up --mock` with a separate `CONNIE_HOME` for a labeled demo instance.

在首次启动创建私有目录后，分别登录两个隔离的配置。完整启用需要重启 Connie。

After the first startup creates the private directories, sign in to each isolated profile and restart Connie.

```sh
export CONNIE_HOME="${CONNIE_HOME:-$HOME/.connie}"
HOME="$CONNIE_HOME/router-home" CODEX_HOME="$CONNIE_HOME/router-home" codex login
HOME="$CONNIE_HOME/worker-home" CODEX_HOME="$CONNIE_HOME/worker-home" codex login
connie stop
connie up --no-open
connie session open --tool codex --cwd "$CONNIE_HOME/data/workspace"
```

在打开的 Worker 终端输入 `start 目标` 创建协作项目。终端以人工模式打开，`delegate` 接收派单，`takeover` 请求中断并在取得停止证据后交回输入权，`say 文本` 发起人工回合。Router 发起的新 Worker 必须先在工作台核对绑定并批准。无可接管终端时，Router 和工作台仍可运行，显性 Worker 降级为不可用。

Enter `start GOAL` in the initial Worker terminal to create the collaboration. Use `delegate` to accept dispatch, `takeover` to interrupt and recover manual input after stop evidence, and `say TEXT` to start a manual turn. Approve Router-requested Workers in the workbench after reviewing the binding. Without a controllable terminal, the Router and workbench remain available and visible Workers are disabled.

宿主验证命令及真实 L2 的人工步骤见[质量规范](docs/testing/README.md#阶段-2b-宿主验收)。 Host commands and the interactive L2 procedure are in the [test guide](docs/testing/README.md#阶段-2b-宿主验收).
