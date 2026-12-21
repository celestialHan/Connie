# Connie

## 产品介绍 / Product overview

Connie 是面向开发者和运维人员的本地 Codex 协同工具。Router 负责派发任务，Worker 在本机执行。你可以在 Web 工作台审批新的 Worker 启动申请，跟踪任务进度并查看执行结果。

Connie coordinates local Codex sessions for developers and operators. The Router delegates tasks to Workers that run on your machine. The web workbench lets you approve Worker launches, track progress, and review results.

## 安装 / Install

Connie 以一个原生 Go 可执行文件发行，支持 macOS 和 Linux 的 amd64 与 arm64。CLI、Server、Daemon、Web 工作台和协作 Skill 都由 `connie` 提供。真实宿主需要可用的 Codex 登录，以及具备所需能力的 Codex CLI `0.165.0` 或更高版本。

Connie ships as one native Go executable for macOS and Linux on amd64 and arm64. The `connie` binary provides the CLI, server, daemon, embedded web workbench, and collaboration skill. Real hosting requires a working Codex login and Codex CLI `0.165.0` or later with the required capabilities.

使用 `CGO_ENABLED=0 go build -mod=readonly -trimpath -o /tmp/connie ./cmd/connie` 从源码构建。`connie up` 使用同一可执行文件启动两个进程。仅重启 Server 并沿用原数据库时，本机 Agent 继续执行，Daemon 重连后补拉遗漏的消息。详见[运行说明](#运行与排障--operation-and-troubleshooting)。

Build from source with `CGO_ENABLED=0 go build -mod=readonly -trimpath -o /tmp/connie ./cmd/connie`. The `connie up` command starts two processes from that executable. When the server restarts with the same database, local agents keep running and the daemon catches up on missed messages after reconnecting. See the [runtime notes](#运行与排障--operation-and-troubleshooting).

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

工作台启动时检查会话，登录后返回原项目。登录有效期为 30 天，在前台使用时自动续期，后台轮询不续期。关闭浏览器或重启 Connie 后仍可继续使用。可在「设置」的「工作台账号」中退出。登录后，实例所有者可直接在会话中审批。若 Codex 尚未授权，点击顶部「登录 Codex」，按系统浏览器提示依次授权缺少登录的配置。有效登录会自动复用，授权后无需手动重启。

To enable Google sign-in on a managed installation, register its exact localhost origin, save the private file above with mode `0600`, and restart both components. Use a public web client ID and exactly one owner identifier per instance. The signed-in owner can review requests directly in the conversation. Workbench sessions last 30 days and renew on foreground use. They survive restarts. Sign out in Settings. Google sign-in and Codex authentication are independent.

**工作台审批。** 批准创建 Worker、开启项目自动批准、允许单次或本会话的沙箱外命令，都需要使用实例所有者的 Google 账号登录。未配置 Google 时，本机工作台仍可查看和拒绝请求、撤销授权、关闭项目自动批准。已生效的项目自动批准会持续到手动关闭。详见[授权的范围与期限](docs/security.md#授权的范围与期限)。

**Workbench approvals.** Sign in as the configured Google owner to approve a Worker launch, enable automatic launches, or grant sandbox exceptions for a command or session. Without Google sign-in, the local workbench still supports reviewing and rejecting requests, revoking grants and turning off automatic launches. Previously authorized automatic launches remain enabled until disabled.

### 工作台设备配对 / Workbench device pairing

单机升级时先执行 `connie stop`，再用新版执行 `connie up` 自动配对。现有工作台登录配置与会话继续使用原目录。

独立部署时，工作台目前支持一个所有者和一台指定设备。Server 使用 `--workbench-home <私有目录>`，在该目录的 `config/` 下配置 Google 登录。工作台仍从 Server 的回环地址访问，远端 Daemon 通过 HTTPS 反向代理访问协作接口，代理需要支持 WebSocket 升级。请勿把工作台和本机管理路由暴露到公网。

在 Server 的私有目录和 Daemon 的 `$CONNIE_HOME` 下分别创建 `config/workbench-device.json`，目录权限为 `0700`，文件权限为 `0600`。两端使用同一个已注册的 Daemon ID（`owner_id` 为 `local-user`）、Daemon 连接的准确来源和单独生成的随机密钥（32 字节，十六进制编码）。仅在设备端按需填写 `allow`，默认不开放远端能力。可选值为 `sessions`（会话查询与接入）、`approvals`（包括命令提权审批）和 `codex`（包括个人历史和配置管理）。授权前请阅读[设备授权](docs/security.md#设备授权)。

```json
{"daemon_id":"YOUR_DAEMON_ID","origin":"https://server.example.org","key":"REPLACE_WITH_64_RANDOM_HEX_DIGITS","google":true,"allow":[]}
```

For a managed upgrade, run `connie stop` followed by `connie up` with the new binary. For standalone pairing, use `--workbench-home` on the Server, configure Google sign-in there and keep browser access on loopback. Proxy only the collaboration API over HTTPS with WebSocket support. Store the pairing file above in each private configuration directory with mode `0600`. Use one registered device owned by `local-user` and a separate random 32-byte key. Only the device's `allow` list grants remote access. Enable `sessions`, `approvals` or `codex` only if you trust the Server with the corresponding operations.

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

继承来源为启动 Daemon 时的 `CODEX_HOME`，默认是 `~/.codex`。仅文件凭据支持链接复用，已有独立登录不会被覆盖。链接允许双向写入，MCP 服务可能启动本机程序。仅在信任所有参与项目的成员和工具时授权。设置对整个实例生效，现有进程需重新启动才能完全应用变更。个人历史不会挂载到后台会话。既有会话需从成员列表手动接入。详见 [配置说明](docs/security.md#codex-环境继承)。

Connie checks again every two minutes. The desktop app is also searched on macOS. Credential and skill links are writable, and MCP servers may execute local programs. Enable sharing only on trusted installations. Changes apply to new or resumed processes across the instance. Existing conversations require explicit attachment.

### 让已有会话加入 / Join from an existing session

Connie 在本机运行时，从已有会话加入指定空间。保存返回的 `session_id`，用于后续命令。会话在已授权目录内主动领取任务，工作台标记成员模式和会话自报结果。

With Connie running locally, join a space from an existing session. Save the returned `session_id` for follow-up commands. The session claims tasks within its authorized directory, and the workbench identifies the member mode and self-reported results.

```sh
connie attach --space SPACE_ID --name "Review session" --json
connie inbox --session CS_ID
connie claim TASK_ID --session CS_ID --json
connie report result --task TASK_ID --session CS_ID --outcome succeeded --summary "Review complete"
connie detach --session CS_ID --json
```

接入时选择会话实际使用的目录。接入不会扩大项目的任务范围或本机权限。提问和汇报进度见 [Worker 命令参考](skills/collab/references/worker.md)。

Use the session’s actual working directory. Joining does not expand project scope or local permissions. See the [Worker reference](skills/collab/references/worker.md) for questions and progress reports.

### 飞书 Router / Feishu Router

同一机器人可以服务多个项目。Server 保管凭据并通过长连接接收消息，各项目分别绑定群和授权成员。

1. 在飞书开放平台为自建应用启用机器人，申请接收群聊提及、回复消息和读取引用的权限。只在需要时申请表情回执或补齐名称的权限。
2. 在 `$CONNIE_HOME/config/feishu-bots.json` 注册机器人，文件权限设为 `0600`。独立 Server 用 `--im-config-dir` 指定配置目录。从[机器人信息](https://open.feishu.cn/document/client-docs/bot-v3/bot-overview)获取 `bot_open_id`，从[企业信息](https://open.feishu.cn/document/server-docs/api-call-guide/calling-process/get-access-token?lang=zh-CN)或事件头获取 `tenant_key`。

   ```json
   [
     {
       "name": "Connie",
       "app_id": "cli_YOUR_APP_ID",
       "app_secret": "YOUR_APP_SECRET",
       "bot_open_id": "ou_YOUR_BOT_ID",
       "tenant_key": "YOUR_TENANT_KEY"
     }
   ]
   ```

3. 启动 Server，在项目「设置 → 关联 IM」中绑定群。用该应用下的 `open_id` 授权成员，不要跨应用复用标识。
4. 首次建立长连接后，在开放平台[配置事件订阅](https://open.feishu.cn/document/ukTMukTMukTM/uYDNxYjL2QTM24iN0EjN/event-subscription-configure-)，订阅 `im.message.receive_v1` 并发布应用。把机器人加入群聊，由授权成员提及它，确认回复回到原消息或话题。

Enable the bot and grant permissions for mentions, replies and quoted messages. Register it in `$CONNIE_HOME/config/feishu-bots.json` with mode `0600`. Start the server, bind the group in Settings → IM and authorize members using this app’s `open_id` values. Once the persistent connection is live, subscribe to `im.message.receive_v1` and publish the app. Invite the bot to the group and verify that a mention from an authorized member receives a reply in the original thread.

## 运行与排障 / Operation and troubleshooting

用独立的 `CONNIE_HOME` 隔离不同实例和模拟环境。只换端口仍会共用本机状态。用 `connie status` 查看实例，`connie doctor` 检查本地存储，`connie logs` 查看日志。命令选项见[实例参考](skills/collab/references/instance.md)。

Use a separate `CONNIE_HOME` for each instance, including mock environments. Changing the port alone leaves local state shared. Use `connie status` for process status, `connie doctor` for storage checks and `connie logs` for diagnostics.

发出消息后没有回复时，按下表定位最后一次确认的位置。用日志中的关联摘要核对同一条消息，避免分享原始凭据或消息内容。

If a message gets no reply, trace the same message through these checkpoints using the correlation hashes in the logs. Keep credentials and message content private.

| 已确认 / Confirmed | 接下来检查 / Check next |
| --- | --- |
| 工作台能打开 / Workbench loads | Daemon 能否连接，目标角色的宿主是否可用？ / Check daemon connectivity and host availability for the target role. |
| Codex 已登录 / Codex is signed in | 沙箱与宿主能力检查是否通过，项目会话能否恢复？ / Check sandbox support, host capabilities and session recovery. |
| 消息已入收件箱 / Message reached the inbox | 目标会话是否收到输入并完成本轮执行？ / Verify delivery to the session and completion of the turn. |
| 宿主已生成答复 / Host produced a reply | Daemon 是否保存回执，Server 是否把答复写回原消息？ / Check the daemon receipt and server confirmation for the original message. |

飞书渠道还要核对平台是否确认回帖，见 [IM 日志](internal/infra/slogx/LOGGING.md#im)。

For Feishu, also check delivery confirmation from the platform. See [IM logs](internal/infra/slogx/LOGGING.md#im).

## 开发检查 / Development checks

在仓库根目录运行 `sh scripts/lint.sh all`。分项命令和工具版本见[研发规范](AGENTS.md#研发规范)。

Run `sh scripts/lint.sh all` from the repository root. See the [development guide](AGENTS.md#研发规范) for individual checks and tool versions.
