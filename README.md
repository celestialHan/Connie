# Connie

## 产品介绍 / Product overview

Connie 是面向开发者和运维人员的本地 Codex 协同工具。Router 负责派发任务，Worker 在本机执行。你可以在 Web 工作台审批新的 Worker 启动申请，跟踪任务进度并查看执行结果。

Connie coordinates local Codex sessions for developers and operators. The Router delegates tasks to Workers that run on your machine. The web workbench lets you approve Worker launches, track progress, and review results.

## 安装 / Install

Connie 以一个原生 Go 可执行文件发行，支持 macOS 和 Linux 的 amd64 与 arm64。CLI、Server、Daemon、Web 工作台和协作 Skill 都由 `connie` 提供。真实宿主需要可用的 Codex 登录，以及具备所需能力的 Codex CLI `0.165.0` 或更高版本。

Connie ships as one native Go executable for macOS and Linux on amd64 and arm64. The `connie` binary provides the CLI, server, daemon, embedded web workbench, and collaboration skill. Real hosting requires a working Codex login and Codex CLI `0.165.0` or later with the required capabilities.

使用 `CGO_ENABLED=0 go build -mod=readonly -trimpath -o /tmp/connie ./cmd/connie` 从源码构建。`connie up` 使用同一可执行文件启动两个进程。仅重启 Server 时，CLI 与 Daemon 按需续签自主协作凭据。详见[运行说明](docs/technical-design/daemon.md#受管生命周期安装与诊断)。

Build from source with `CGO_ENABLED=0 go build -mod=readonly -trimpath -o /tmp/connie ./cmd/connie`. The `connie up` command starts two processes from that executable. After a server-only restart, the CLI and daemon renew cooperative credentials on demand. See the [runtime notes](docs/technical-design/daemon.md#受管生命周期安装与诊断).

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

### Google 登录 / Google sign-in

受管实例可通过私有配置启用 Google 登录。使用 Google Web 客户端，在 Google Auth Platform 添加工作台的准确来源（例如 `http://localhost:8787`）。停服后在 `$CONNIE_HOME/config/google.json` 中保存以下配置，文件权限为 `0600`，然后重新启动。每个实例独立选择所有者。也可以用 `owner_sub` 替代 `owner_gmail`，值为受信任的 Google 账号 subject。不要填写客户端密钥。

```json
{"client_id":"YOUR_CLIENT_ID.apps.googleusercontent.com","owner_gmail":"your-account@gmail.com"}
```

工作台启动时检查会话，登录后返回原项目。登录有效期为 30 天，在前台使用时自动续期，后台轮询不续期。关闭浏览器或重启 Connie 后仍可继续使用。可在「设置」的「工作台账号」中退出。在此模式下，用户直接在会话中审批，无需绑定通行密钥。若 Codex 尚未授权，点击顶部「登录 Codex」，按系统浏览器提示依次授权缺少登录的配置。有效登录会自动复用，授权后无需手动重启。

To enable Google sign-in on a managed installation, register its exact localhost origin, save the private file above with mode `0600`, and restart both components. Use a public web client ID and exactly one owner identifier per instance. The signed-in owner can review requests directly in the conversation. Workbench sessions last 30 days and renew on foreground use. They survive restarts. Sign out in Settings. Google sign-in and Codex authentication are independent.

### 未配置 Google 时的审批 / Local passkey approvals

首次启动后，在自己的终端运行以下命令。打开输出的私密链接，在两分钟内按浏览器提示完成绑定。请勿将链接发给 Agent 或其他人。

After the first start, run this in your own terminal. Open the private link within two minutes and follow the browser prompt. Keep the link private, including from agents.

```sh
connie approvals setup
```

用 `connie status` 显示的 **localhost** 地址进入工作台。批准新 Worker、开启项目自动批准、批准沙箱外命令或授予会话持续权限时，需要通过通行密钥验证。拒绝和撤销无需验证。请核对工作目录、命令及授权范围。没有密钥时仍可使用沙箱内功能。请使用支持 WebAuthn JSON API 的新版浏览器。

Open the **localhost** workbench URL from `connie status`. Approving a Worker launch, enabling automatic launches, or allowing sandbox exceptions for one command or a session requires a passkey. Review the directory, command and scope first. Rejection, revocation and sandboxed work remain available without a passkey. Use a current browser with WebAuthn JSON support.

升级时先停止旧进程，使用新版本重新启动 Server 和 Daemon。旧版未经验证的自动批准偏好和未启动的授权会失效。详见[授权范围与恢复](docs/technical-design/decisions.md#本机审批与通行密钥)。

When upgrading, stop both old processes and restart with the new binary. Unverified auto-approval preferences and unused launch grants expire on upgrade.

### Router / Worker 登录 / Sign-in

默认工作台地址是 http://localhost:8787/workbench/。首次启动会创建独立的 Router 和 Worker 配置。默认分别登录这两份配置。启用 Google 登录的实例可在「设置 → Codex 环境 → 管理」中分别授权 Router 和 Worker 复用本机登录、模型偏好和指令、个人技能及 MCP 服务。没有项目时可直接从工作台首页管理。

The default workbench URL is http://localhost:8787/workbench/. The first start creates separate Router and Worker profiles. Sign in separately by default. On a Google-protected installation, open Settings → Codex Environment to opt each role into local file credentials, preferences, skills or MCP servers. This is also available before you create a project.

Windows 用户先运行 `wsl` 并在默认发行版内执行以下命令。

On Windows, run `wsl` and execute these commands inside the default distribution.

```sh
export CONNIE_HOME="${CONNIE_HOME:-$HOME/.connie}"
HOME="$CONNIE_HOME/router-home" CODEX_HOME="$CONNIE_HOME/router-home" codex login
HOME="$CONNIE_HOME/worker-home" CODEX_HOME="$CONNIE_HOME/worker-home" codex login
```

Daemon 每两分钟重新检测，也可在工作台点「重新检测」。指定 `CONNIE_CODEX_BIN` 的绝对路径后，路径失效会直接报错。未指定时依次检查 PATH、登录 Shell 以及 macOS 上的 ChatGPT.app 和 Codex.app。

继承来源为启动 Daemon 时的 `CODEX_HOME`，默认是 `~/.codex`。仅文件凭据支持链接复用，已有独立登录不会被覆盖。链接允许双向写入，MCP 服务可能启动本机程序。仅在信任所有参与项目的成员和工具时授权。设置对整个实例生效，现有进程需重新启动才能完全应用变更。个人历史不会挂载到后台会话。既有会话需从成员列表手动接入。详见 [配置说明](docs/technical-design/daemon.md#codex-环境继承)。

Connie checks again every two minutes. The desktop app is also searched on macOS. Credential and skill links are writable, and MCP servers may execute local programs. Enable sharing only on trusted installations. Changes apply to new or resumed processes across the instance. Existing conversations require explicit attachment.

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
