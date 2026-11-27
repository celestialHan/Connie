# Connie

## 产品介绍 / Product overview

Connie 是面向开发者和运维人员的本地 Codex 协同工具。Router 负责派发任务，Worker 在本机执行。你可以在 Web 工作台审批新的 Worker 启动申请，跟踪任务进度并查看执行结果。

Connie coordinates local Codex sessions for developers and operators. The Router delegates tasks to Workers that run on your machine. The web workbench lets you approve Worker launches, track progress, and review results.

## 安装 / Install

运行需要支持 `node:sqlite` 和 `import.meta.main` 的 Node.js（推荐 Node.js 24）。远程安装器会在下载前校验这两项能力。使用真实 Worker 时，还需要 Codex CLI `0.165.0` 或更高版本及所需能力。

Connie requires Node.js with `node:sqlite` and `import.meta.main`. The remote installers check both before downloading. Node.js 24 is recommended. Real Workers also require Codex CLI `0.165.0` or later with the required capabilities.

上面的 Node.js 要求适用于现有发行包。Stage B 源码候选可用 `CGO_ENABLED=0 go build -mod=readonly -trimpath -o /tmp/connie ./server/cmd/connie` 构建。该候选的 `connie up` 用同一 Go 二进制启动两个进程，真实宿主依赖独立登录的 Codex 配置。仅重启 Server 时，Go CLI 和 Daemon 会自动续签自主协作凭据并重试因凭据失效被拒的请求。受控 Worker 在经过核对的批准目录启动。详情和验收边界见 [Stage B 运行说明](docs/design-docs/go-stage-b.md)。

The Node.js requirement above applies to the existing release package. Build the Stage B candidate with `CGO_ENABLED=0 go build -mod=readonly -trimpath -o /tmp/connie ./server/cmd/connie`. Its `connie up` starts two processes from the same Go executable. Real hosting requires independently authenticated Codex profiles. After a server-only restart, the Go CLI and daemon renew cooperative credentials and retry requests rejected because the credential is stale. Controlled Workers start in their verified, approved working directory. See the [Stage B runtime notes](docs/design-docs/go-stage-b.md).

### macOS / Linux

```sh
curl -fsSL https://raw.githubusercontent.com/celestialHan/Connie/main/scripts/install.sh | sh
```

按安装器输出的命令设置 PATH，然后运行 `connie up`。

Run the PATH command printed by the installer, then run `connie up`.

### Windows

需要默认 WSL 2 Linux 发行版。在该发行版的登录 shell PATH 上安装对应架构的 Linux Node.js。使用真实 Worker 时，也在该发行版内安装 Codex CLI。

Set up a default WSL 2 Linux distribution and install Linux Node.js for your architecture on its login shell PATH. Install Codex CLI in the same distribution for real Workers.

```powershell
powershell -ExecutionPolicy Bypass -c "irm https://raw.githubusercontent.com/celestialHan/Connie/main/scripts/install.ps1 | iex"
```

打开新终端并运行 `connie up`。

Open a new terminal and run `connie up`.

### Router / Worker 登录 / Sign-in

默认工作台地址是 http://127.0.0.1:8787/workbench/。首次启动会创建独立的 Router 和 Worker 配置。要启用真实 Codex 执行，分别登录这两份配置，然后重启 Connie。

The default workbench URL is http://127.0.0.1:8787/workbench/. The first start creates separate Router and Worker profiles. To enable real Codex execution, sign in to both profiles and restart Connie.

Windows 用户先运行 `wsl` 并在默认发行版内执行以下命令。

On Windows, run `wsl` and execute these commands inside the default distribution.

```sh
export CONNIE_HOME="${CONNIE_HOME:-$HOME/.connie}"
HOME="$CONNIE_HOME/router-home" CODEX_HOME="$CONNIE_HOME/router-home" codex login
HOME="$CONNIE_HOME/worker-home" CODEX_HOME="$CONNIE_HOME/worker-home" codex login
```

回到运行安装器的终端，执行 `connie stop` 和 `connie up`。

Return to the installation terminal and run `connie stop` and `connie up`.

### 让已有会话加入 / Join from an existing session

Connie 在本机运行时，从已有会话加入指定空间。保存返回的 `session_id`，用于后续命令。会话在已授权目录内主动领取任务，工作台标记成员模式和会话自报结果。

With Connie running locally, join a space from an existing session. Save the returned `session_id` for follow-up commands. The session claims tasks within its authorized directory, and the workbench identifies the member mode and self-reported results.

```sh
connie attach --space SPACE_ID --name "Review session" --json
connie inbox --session CS_ID --json
connie claim TASK_ID --session CS_ID --json
connie report result --task TASK_ID --session CS_ID --outcome succeeded --summary "Review complete"
connie detach --session CS_ID --json
```

目录选择、提问和汇报进度见[自主协作协议](docs/design-docs/protocol.md#已有会话自主协作)。

See the [cooperative protocol](docs/design-docs/protocol.md#已有会话自主协作) for selecting a directory, asking questions, and reporting progress.
