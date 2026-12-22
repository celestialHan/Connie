# Connie

**Connie 是一款极简的多人多 Agent 协同产品，让多个独立的 Agent Session 组成 Router-Worker 架构的协同团队**

[English](README.en.md) · [快速开始](#快速开始) · [使用案例](#使用案例) · [接入已有会话](#接入已有会话) · [架构设计](docs/architecture.md) · [安全边界](docs/security.md)

Connie 项目的目的是探索**极简的，Agent-Friendly 的协同产品架构**。其完全复用用户的 Agent Session 去搭建协同团队，框架会启动一个独立的 Router Session，其可以拆分任务，启动多个 Worker Session 并协调他们的工作。用户可以将本地已有的 Agent Session 加入团队作为 Worker Session，并复用之前的存量上下文。用户只需要和 Router 进行交互，无需感知 Worker 的执行细节

Connie 采用「Runtime Daemon + Server」的架构，可以支持单机协同和跨设备多人协同部署。命令行、工作台、Server 和 Daemon 随同一个 Go 可执行文件发布。个人可以在一台电脑上运行全部组件，团队可以共享 Server，在各自的电脑上运行 Daemon。

```mermaid
flowchart LR
    U["用户"] -->|提出目标| R["Router"]
    R -->|分派任务| A["已有 Worker · 沿用会话上下文"]
    R -->|获批后启动| B["新建 Worker · 独立执行"]
    A -->|汇报结果| R
    B -->|汇报结果| R
    R -->|核对并交付| U
```

## 目前支持的 Agent

当前仅支持 Codex，其他 Agent 正在适配中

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

已配置 [Google 所有者登录](README.en.md#workbench-approvals)时，点击顶部「登录 Codex」完成授权。未配置时，在运行 Connie 的电脑上执行以下命令。先确认当前终端的 `CONNIE_HOME` 与启动时一致。只想试聊时，执行第一条即可。Daemon 会定期重新检测。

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

## 使用案例

我们用 Connie 检查了这份 README。把两个会话接入项目后，只向 Router 提了一个要求。

> 帮我检查 README，找出失效的链接，再看看中英文版的安装命令是否一致。

Router 把任务分给两个 Worker。「链接检查」找到了两处指向已删除标题的链接。「安装验证」对比了登录、安装和源码构建这三组命令，确认中英文一致，且都通过了 Shell 语法检查。两份结果回到原对话，Router 列出了需要修改的文件和链接。

![Connie 工作台中，Router 将 README 检查分给两个 Worker，并在原对话汇总结果](docs/readme-demo.jpg)

*本地演示使用修复前的文档。脚本模拟 Agent，任务派发、领取、结果回传和工作台展示均通过 Connie 完成。*

## 接入已有会话

| 1. 点击成员列表中 Worker 右侧的「＋」 | 2. 选择 Codex，勾选一个或多个会话，点击「接入项目」 |
| :---: | :---: |
| ![成员列表中 Worker 右侧的加号按钮](docs/readme-attach-entry.jpg) | ![接入已有会话窗口中已勾选「链接检查」和「安装验证」](docs/readme-attach-sessions.jpg) |

也可以让已有会话在自己的工作目录下运行以下命令，将 `SPACE_ID` 换成目标项目的 ID。

```sh
connie attach --space SPACE_ID --name "链接检查" --json
```

保存返回的 `session_id`。用 `connie inbox --session CS_ID` 查看消息，收到任务后先领取再执行。接入不会扩大原会话的本机权限。详见 [Worker 命令参考](skills/collab/references/worker.md)。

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

## 了解设计与参与开发

- [产品设计](docs/product-design.md) · [系统架构](docs/architecture.md) · [断线与恢复](docs/reliability.md)
- [开发指南](AGENTS.md) · [测试命令](package.json) · [Lint 配置](.github/lint/README.md)
- [私下报告安全问题](SECURITY.md) · [MIT 许可证](LICENSE) · [第三方声明](THIRD_PARTY_NOTICES.txt)
