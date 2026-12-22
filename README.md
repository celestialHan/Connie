# Connie

**Connie 让你和队友的本地 Codex 会话协作完成同一个项目。**

[English](README.en.md) · [快速开始](#快速开始) · [接入已有会话](#接入已有会话) · [架构设计](docs/architecture.md) · [安全边界](docs/security.md)

把目标发给 **Router**，它会拆分任务、协调多个 **Worker**，核对结果后在原对话里回复你。你可以沿用熟悉项目的已有会话，也可以为一次独立评审新建会话。每个 Worker 都在所属成员的电脑上执行任务。

命令行、工作台、Server 和 Daemon 随同一个 Go 可执行文件发布。个人可以在一台电脑上运行全部组件，团队可以共享 Server，在各自的电脑上运行 Daemon。

## 快速开始

**把下面这段话发给你的 Codex。**

```text
请按 https://github.com/celestialHan/Connie 的 README 帮我安装并启动 Connie。
优先安装适配本机的最新正式版（vX.Y.Z），没有对应安装包时再从源码构建。
校验失败请停止。用独立目录和空闲端口，保留已有实例和配置。
检查 Codex CLI 和 connie status，确认工作台能打开后发我地址和停止命令。
需要登录或审批时请让我本人操作。
```

打开 Codex 返回的工作台地址。Router 就绪后，点击「创建项目」，在 Router 会话里问「17 × 23 等于多少？」收到 **391** 就跑通了第一轮对话。

<details>
<summary>启动后如何登录 Codex？</summary>

请先确认执行电脑已安装 Codex CLI 0.165.0 或更高版本。若启动后才安装，请运行 `connie stop` 再运行 `connie up`。Router 和受控 Worker 默认使用各自的 Codex 配置。首次看到 `degraded` 且原因为 `isolated_home_not_logged_in`，表示独立配置尚未登录。

已配置 [Google 所有者登录](#工作台审批)时，点击顶部「登录 Codex」完成授权。未配置时，在运行 Connie 的电脑上执行以下命令。先确认当前终端的 `CONNIE_HOME` 与启动时一致。只想试聊时，执行第一条即可。Daemon 会定期重新检测。

```sh
HOME="$CONNIE_HOME/router-home" CODEX_HOME="$CONNIE_HOME/router-home" codex login
HOME="$CONNIE_HOME/worker-home" CODEX_HOME="$CONNIE_HOME/worker-home" codex login
```

</details>

<details>
<summary>手动安装 · 使用官方预编译包</summary>

以下两种安装方式均使用 `~/.connie-preview` 和[默认工作台地址](http://localhost:8787/workbench/)。端口已占用时，将最后一行换成 `connie up --port 8790`。在同一终端运行 `connie stop` 即可停止该实例。

支持 macOS、Linux 和 Windows 下的 WSL 2，架构为 amd64 或 arm64。在 [Releases](https://github.com/celestialHan/Connie/releases) 中选择带有 `SHA256SUMS.txt` 和对应平台压缩包的正式版。安装器会识别平台并校验压缩包，无需安装 Go。

以下以 `v0.1.0` 为例，请将版本号替换为已发布的标签。如果还没有 `vX.Y.Z` 正式版，请使用下方的源码构建方式。

```sh
export CONNIE_HOME="$HOME/.connie-preview"
export CONNIE_VERSION=v0.1.0
url="https://raw.githubusercontent.com/celestialHan/Connie/$CONNIE_VERSION/scripts/install.sh"
installer=$(curl -q -fsSL --proto '=https' --proto-redir '=https' "$url") &&
  printf '%s\n' "$installer" | sh &&
  export PATH="$CONNIE_HOME/bin/$CONNIE_VERSION:$PATH" &&
  connie up
```

</details>

<details>
<summary>从源码构建 · 尚无正式版或参与开发时使用</summary>

需要 Git 和 Go 1.26.0 或更高版本。运行工作台无需另装 Node.js 或数据库。

```sh
export CONNIE_HOME="$HOME/.connie-preview"
git clone https://github.com/celestialHan/Connie.git &&
  cd Connie &&
  mkdir -p tmp/bin &&
  CGO_ENABLED=0 go build -mod=readonly -trimpath -o tmp/bin/connie ./cmd/connie &&
  export PATH="$PWD/tmp/bin:$PATH" &&
  connie up
```

</details>

## 一次发布前检查

假设你改了登录逻辑，想在发版前找出风险。先[接入已有会话](#接入已有会话)，将它命名为「登录模块评审」，再把这段话发给 Router。

> 请让「登录模块评审」检查这次改动，再找一个独立会话验证退出后旧会话是否失效。把已验证的结论、证据和还没测的场景一起发给我。

```mermaid
flowchart LR
    U["你"] -->|目标| R["Router"]
    R -->|审查变更| A["已有 Worker"]
    R -->|独立验证| B["新建 Worker"]
    A -->|风险与代码位置| R
    B -->|测试结果| R
    R -->|结论与待确认项| U
```

- **沿用上下文。** 已有 Worker 保留自己的会话历史和执行控制权，主动领取任务并汇报结果。工作台标明哪些结果来自会话自报。
- **独立验证。** Router 可以申请新建受控 Worker。你在对话里核对工作目录和原因，批准后由本机 Daemon 启动。新会话不会自动继承个人聊天历史。
- **核对交付。** 你可以在「任务」里看分工，也可以直接和某个 Worker 讨论细节。私聊只留在对应会话。Router 依据任务报告和可核查的证据给出结论。

### 接入已有会话

在成员列表的 Worker 旁点击「接入已有会话」，选择要加入的本机会话。也可以让已有会话在自己的工作目录下运行以下命令，将 `SPACE_ID` 换成目标项目的 ID。

```sh
connie attach --space SPACE_ID --name "登录模块评审" --json
```

保存返回的 `session_id`。用 `connie inbox --session CS_ID` 查看消息，收到任务后先领取再执行。接入不会扩大原会话的本机权限。详见 [Worker 命令参考](skills/collab/references/worker.md)。

## 工作台审批

**Codex 登录让 Agent 执行任务，Google 登录让工作台识别实例所有者。** 在工作台批准新建 Worker、启用项目自动批准或允许沙箱外命令，都需要所有者登录。未配置 Google 时，仍可查看、拒绝请求或撤销已有授权。

<details>
<summary>配置 Google 登录和管理授权</summary>

1. 为 Google Web 客户端登记工作台的准确来源，例如 `http://localhost:8787`。如果换了端口，同步修改来源。
2. 执行 `connie stop`。在 `$CONNIE_HOME/config/google.json` 中保存以下配置，替换示例值，将文件权限设为 `0600`。只需要公开的客户端 ID，请勿填写客户端密钥。
3. 运行 `connie up`，使用指定账号登录。也可以用 Google 账号的 `owner_sub` 替代 `owner_gmail`，两者只填一个。

```json
{
  "client_id": "YOUR_CLIENT_ID.apps.googleusercontent.com",
  "owner_gmail": "your-account@gmail.com"
}
```

工作台登录有效期为 30 天，前台使用时自动续期。在「设置 → 工作台账号」中退出。项目自动批准会持续到手动关闭，退出登录不会撤销它。请按需选择[授权范围](docs/security.md#授权的范围与期限)。

在「设置 → Codex 环境 → 管理」中，可分别允许 Router 和 Worker 复用本机的登录、偏好、指令、技能或 MCP 服务。来源为 Daemon 启动时的 `CODEX_HOME`，默认是 `~/.codex`。文件链接可双向写入，MCP 服务可能运行本机程序。变更影响整个实例，已有进程需要重启才能完全生效。详见 [Codex 环境继承](docs/security.md#codex-环境继承)。

</details>

## 团队接入

Server 记录项目成员、任务归属和审批。每台电脑上的 Daemon 主动连接 Server，管理本机 Agent 并回传结果。项目消息和任务报告会经过 Server。请仅接入可信设备，保持工作台及本机管理接口仅在回环地址可用。

<details>
<summary>独立部署时配对工作台与设备</summary>

单机运行 `connie up` 会自动配对。独立部署时，工作台目前支持一位所有者和一台指定管理设备。Server 使用 `--workbench-home` 指定私有目录，并在其中配置 Google 登录。远端 Daemon 通过支持 WebSocket 升级的 HTTPS 反向代理访问协作接口。

在 Server 私有目录和 Daemon 的 `$CONNIE_HOME` 下分别创建 `config/workbench-device.json`，目录权限为 `0700`，文件权限为 `0600`。两端填写同一个已注册的 Daemon ID（`owner_id` 为 `local-user`）、Daemon 实际连接的服务来源和单独随机生成的 32 字节密钥（64 位十六进制）。

```json
{
  "daemon_id": "YOUR_DAEMON_ID",
  "origin": "https://server.example.org",
  "key": "REPLACE_WITH_64_RANDOM_HEX_DIGITS",
  "google": true,
  "allow": []
}
```

只在设备端按需开放 `sessions`（查询与接入会话）、`approvals`（包括命令提权审批）或 `codex`（包括个人历史和配置管理）。启用前先阅读[设备授权](docs/security.md#设备授权)。

</details>

### 飞书 Router / Feishu Router

<details>
<summary>让授权成员从飞书群联系 Router</summary>

1. 为飞书自建应用启用机器人，申请接收群聊提及、回复消息和读取引用的权限。获取[机器人标识](https://open.feishu.cn/document/client-docs/bot-v3/bot-overview)和[租户标识](https://open.feishu.cn/document/server-docs/api-call-guide/calling-process/get-access-token?lang=zh-CN)。
2. 在 `$CONNIE_HOME/config/feishu-bots.json` 注册机器人，文件权限设为 `0600`。独立 Server 用 `--im-config-dir` 指定配置目录。
3. 启动 Server，在项目「设置 → 关联 IM」中绑定群，用该应用下的 `open_id` 授权成员。同一个机器人可以服务多个项目。
4. 首次建立长连接后，在开放平台[配置事件订阅](https://open.feishu.cn/document/ukTMukTMukTM/uYDNxYjL2QTM24iN0EjN/event-subscription-configure-)，订阅 `im.message.receive_v1` 并发布应用。将机器人加入群，由授权成员提及它，检查回复是否回到原话题。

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

</details>

## 运行与排障

| 遇到的问题 | 先检查什么 |
| --- | --- |
| 工作台打不开 | 用 `connie status` 核对实例地址和两个进程的状态。 |
| 找不到 Codex | 启动前将 `CONNIE_CODEX_BIN` 设为 Codex 可执行文件的绝对路径。 |
| 只有欢迎语，发消息后没有回复 | 确认 Router 使用的 Codex 配置已登录，再用 `connie logs --component daemon --tail 50` 检查宿主能力和会话恢复。 |
| Worker 启动请求一直待审批 | 返回 Router 会话查看审批卡片，核对所有者登录和请求是否过期。 |
| 工作台有答复，飞书没有 | 核对群绑定、成员标识和[平台回帖记录](internal/infra/slogx/LOGGING.md#im)。 |
| 本地数据异常 | 在对应的 `CONNIE_HOME` 下执行 `connie doctor` 检查存储。 |

用 `connie stop` 停止当前实例。升级时先停旧进程，再用新版执行 `connie up`。多实例须使用不同的目录和端口。详见[实例管理](skills/collab/references/instance.md)。

## 了解设计与参与开发

- [产品设计](docs/product-design.md) · [系统架构](docs/architecture.md) · [断线与恢复](docs/reliability.md)
- [开发指南](AGENTS.md) · [测试命令](package.json) · [Lint 配置](.github/lint/README.md)
- [私下报告安全问题](SECURITY.md) · [MIT 许可证](LICENSE) · [第三方声明](THIRD_PARTY_NOTICES.txt)
