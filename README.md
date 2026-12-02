# Connie

## 产品介绍 / Product overview

Connie 是面向开发者和运维人员的本地 Codex 协同工具。Router 负责派发任务，Worker 在本机执行。你可以在 Web 工作台审批新的 Worker 启动申请，跟踪任务进度并查看执行结果。

Connie coordinates local Codex sessions for developers and operators. The Router delegates tasks to Workers that run on your machine. The web workbench lets you approve Worker launches, track progress, and review results.

## 安装 / Install

Connie 以一个原生 Go 可执行文件发行，支持 macOS 和 Linux 的 amd64 与 arm64。CLI、Server、Daemon、Web 工作台和协作 Skill 都由 `connie` 提供。真实宿主需要各自登录的 Codex 配置，以及具备所需能力的 Codex CLI `0.165.0` 或更高版本。

Connie ships as one native Go executable for macOS and Linux on amd64 and arm64. The `connie` binary provides the CLI, server, daemon, embedded web workbench, and collaboration skill. Real hosting requires separate authenticated Codex profiles and Codex CLI `0.165.0` or later with the required capabilities.

使用 `CGO_ENABLED=0 go build -mod=readonly -trimpath -o /tmp/connie ./server/cmd/connie` 从源码构建。`connie up` 使用同一可执行文件启动两个进程。仅重启 Server 时，CLI 与 Daemon 按需续签自主协作凭据。详见[运行说明](docs/technical-design/daemon.md#受管生命周期安装与诊断)。

Build from source with `CGO_ENABLED=0 go build -mod=readonly -trimpath -o /tmp/connie ./server/cmd/connie`. The `connie up` command starts two processes from that executable. After a server-only restart, the CLI and daemon renew cooperative credentials on demand. See the [runtime notes](docs/technical-design/daemon.md#受管生命周期安装与诊断).

### macOS / Linux

```sh
curl -fsSL https://raw.githubusercontent.com/celestialHan/Connie/main/scripts/install.sh | sh
```

按安装器输出的命令设置 PATH，然后运行 `connie up`。

Run the PATH command printed by the installer, then run `connie up`.

### Windows

需要默认 WSL 2 Linux 发行版。PowerShell 安装器在该发行版内安装原生 Linux 二进制。使用真实 Worker 时，也在该发行版内安装 Codex CLI。

Set up a default WSL 2 Linux distribution. The PowerShell installer installs the native Linux binary there. Install Codex CLI in the same distribution for real Workers.

```powershell
powershell -ExecutionPolicy Bypass -c "irm https://raw.githubusercontent.com/celestialHan/Connie/main/scripts/install.ps1 | iex"
```

运行 `wsl`，在 Linux shell 内执行安装器输出的 PATH 命令，再运行 `connie up`。

Run `wsl`, apply the PATH command printed by the installer in the Linux shell, then run `connie up`.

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

在安装 Connie 的 shell 中，执行 `connie stop` 和 `connie up`。

In the shell where you installed Connie, run `connie stop` and `connie up`.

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

目录选择、提问和汇报进度见[自主协作协议](docs/technical-design/server.md#已有会话自主协作协议)。

See the [cooperative protocol](docs/technical-design/server.md#已有会话自主协作协议) for selecting a directory, asking questions, and reporting progress.

### 飞书 Router / Feishu Router

Server 注册飞书机器人后，在项目的「设置 → 关联 IM」选择飞书并绑定群。Server 管理长连接、表情回执和 Router 自动回复。见 [IM 流程](docs/technical-design/architecture.md#im-流程)。

Register a bot with the Server and bind a Feishu group in the project's IM settings. The Server manages the connection, reactions, and Router replies. See [IM setup](docs/technical-design/architecture.md#im-流程).

## 开发检查 / Development checks

在仓库根目录运行 `sh scripts/lint.sh all`。分项命令和工具版本见[研发规范](AGENTS.md#研发规范)。

Run `sh scripts/lint.sh all` from the repository root. See the [development guide](AGENTS.md#研发规范) for individual checks and tool versions.
