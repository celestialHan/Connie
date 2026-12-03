# 主要技术决策

本页只记录当前源码实现中已经落地并持续生效的主要技术决策。组件拆分与核心链路见 [architecture.md](architecture.md)，模块细则见 [server.md](server.md)、[cli.md](cli.md)、[daemon.md](daemon.md) 与 [storage.md](storage.md)。

1. **核心技术栈**
   - **单一可执行文件与系统编程**：服务端（Server）、守护进程（Daemon）与命令行（CLI）统一采用 Go `1.26.0`（`CGO_ENABLED=0`）编译为单个静态二进制 `connie`，通过标准库 `embed.FS` 内嵌前端静态资源与协作技能模板，直接支持 Linux 与 macOS 的 `amd64`/`arm64`（Windows 在 WSL 2 内运行对应 Linux 归档）；本机私有文件锁与 Linux `pidfd` 进程核验使用 `golang.org/x/sys`。
   - **通信与宿主协议**：跨端协作与静态托管基于标准库 `net/http`；CLI 与本机 Daemon 控制面采用带 Bearer 鉴权的私有 Unix Domain Socket HTTP RPC；Daemon 与本地 Codex CLI（`>= 0.165.0`）通过子进程 `stdio` JSON-RPC 2.0（`codex app-server --listen stdio://`，Router 另可选 `codex exec --json`）通信。
   - **持久化与可观测**：两端嵌入式数据库统一使用纯 Go 零 CGO SQLite 驱动 `modernc.org/sqlite`（`v1.63.0`），本机配置与会话绑定采用私有目录原子文件读写（`privatefs`），结构化日志基于标准库 `log/slog`。
   - **Web 前端与契约测试**：工作台（`/workbench/`）与只读观察页（`/observe/`）采用原生 HTML、CSS 与 ES Module JavaScript，不引入前端框架、打包器或外部 CDN/字体/图标库；JS 单测与 JSON Schema 契约测试使用 Node.js 24 内置 `node:test`。

2. **Server 与 Daemon 逻辑隔离，支持同机部署或分开部署**
   - Server 与 Daemon 在进程职责、鉴权身份与数据存储上完全逻辑隔离：两端各自维护独立的 SQLite 数据库（`server.db` 与 `daemon.db`）和目录边界，不共享文件系统或跨库事务，跨端统一通过 `/v1/collab/*` HTTP 轮询、认领与事件回执推进协作状态（`ws_wakeup=false`、`http_fallback=true`）。Daemon 另维持一条 WebSocket 长连接用于连接保活。
   - 部署形态上既支持通过 `connie up` 在同一台机器上受管拉起回环 Server 与本地 Daemon，也支持将 `connie server` 独立部署运行，再由另一台机器或独立环境的 `connie daemon run --server <origin>`（及 CLI `connie login` / `CONNIE_SERVER`）通过显式 HTTP/HTTPS 地址远程接入。

3. **Router 后台运行，Worker 同时支持 Router 受控派生与用户已有会话加入**
   - **Router 如何启动**：项目需要启动 Router 时，Server 生成一条 `wake` 工作项。Daemon 认领后，向 Server 申请短时 Router 凭据。凭据绑定本次认领和 Router 的运行代次（`router_epoch`）。Daemon 随后在独立的 `router-home` 中启动后台 Codex 会话。
   - **Router 的运行模式**：默认使用 `app-server` 维持 Codex 会话。Router 可以执行 Shell 命令、写入自己的工作目录 `router-work/<session_id>`，也可以联网，例如通过 Connie CLI 访问 Server。选用 `exec` 时，Daemon 每轮运行一次 `codex exec`，使用只读沙箱并关闭 Shell 工具和沙箱网络。
   - **Codex 权限与 Worker 启动审批**：两种模式都把 Codex 的审批策略设为 `never`，超出沙箱权限的操作无法通过 Codex 弹窗申请放行。Router 申请新建受控 Worker 时，Connie 会在工作台显示启动审批，用户批准后才会启动。
   - **Router 如何调度任务**：Router 调用协作工具，由 Daemon 转发请求，以查询或更新项目状态、派发任务。每个 Daemon 最多同时托管 3 个活跃 Router。
   - **Worker 支持由 Router 派生（审批门禁 + 隔离无窗后台进程）**：Router 请求派生 Worker 时先在 Server 生成绑定角色、工作目录、工具、理由与有效期的 `binding_hash`；须经用户明确批准并由 Daemon 提交一次性 `approval_ticket` 与 `binding_hash` 消费启动票据后，才在隔离家目录 `worker-home` 与获批工作目录下通过 `codex app-server --listen stdio://` 后台拉起受控 Codex 子进程（不注入终端启动器，强制核验原生证据 `visible=false`、`intervenable=false` 且默认开启任务委派），随后凭 `attach_proof` 自动挂载至空间并由 Daemon 独占轮次（`Reserve`/`Start`/`Release`、支持运行中 `steer` 与 `turn/interrupt`）托管执行；若启动或策略校验失败则记录 `unknown`/`failed` 证据，禁止自动重试或回退弹出可见终端。
   - **支持用户将已有会话加入空间成为 Worker**：用户在外部已打开的本地会话可通过 `connie attach`（默认 `cooperative` 自主协作模式）经本机 Unix Socket 向 Daemon 提交本地登记密钥摘要加入空间；Server 将其与 Daemon 受控工作队列隔离，由该会话通过 CLI 自主拉取专属收件箱（`connie inbox`）、经 Daemon 两阶段工作目录与授权范围核验后认领任务（`connie claim`），并以 `self_report` 证据自报进度与终态（`connie report`）（若是由 Daemon `session open` 预拉起的本机受控会话，也可经 `connie attach --mode controlled` 凭宿主 `attach_proof` 挂载为受控 Worker）。
   - **Router 和 Worker 共用收件箱实现**。Server 先持久化条目，再由 Daemon 通过会话宿主发出提醒。已读确认与任务执行分别推进。详见 [收件箱与会话提醒](architecture.md#收件箱与会话提醒)。

4. **app-server Router 的 CLI 直接访问 Server**
   - **决策**。在 Router 独立的工作区沙箱中启用 `sandbox_workspace_write.network_access`。Router 使用绑定当前项目和认领的短时凭据，通过 `connie inbox`、`connie send` 和 `connie reply` 访问 Server。新建与恢复线程都校验生效的沙箱策略。
   - **原因与边界**。Codex 0.165.0 在禁用网络时也拦截本机回环 HTTP。内置网络设置无法把现有 CLI 的直连限定在 Connie 端口。启用后 Router shell 具有一般出站权限，包括回环、内网与公网。工作区写入范围和审批策略继续受宿主校验。受管 Worker 及 `exec` 后端保持只读、关闭网络的沙箱。
