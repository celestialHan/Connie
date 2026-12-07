# 主要技术决策

本页只记录当前源码实现中已经落地并持续生效的主要技术决策。组件拆分与核心链路见 [architecture.md](architecture.md)，模块细则见 [server.md](server.md)、[cli.md](cli.md)、[daemon.md](daemon.md) 与 [storage.md](storage.md)。

1. **核心技术栈**
   - **单一可执行文件与系统编程**：服务端（Server）、守护进程（Daemon）与命令行（CLI）统一采用 Go `1.26.0`（`CGO_ENABLED=0`）编译为单个静态二进制 `connie`，通过标准库 `embed.FS` 内嵌前端静态资源与协作技能模板，直接支持 Linux 与 macOS 的 `amd64`/`arm64`（Windows 在 WSL 2 内运行对应 Linux 归档）；本机私有文件锁与 Linux `pidfd` 进程核验使用 `golang.org/x/sys`。
   - **通信与宿主协议**：服务端使用标准库 `net/http` 的 `http.Server`，全部 HTTP 入口由 chi 登记与匹配。CLI 与本机 Daemon 控制面采用带 Bearer 鉴权的私有 Unix Domain Socket HTTP RPC；Daemon 与本地 Codex CLI（`>= 0.165.0`）通过子进程 `stdio` JSON-RPC 2.0（`codex app-server --listen stdio://`，Router 另可选 `codex exec --json`）通信。
   - **持久化与可观测**：两端嵌入式数据库统一使用纯 Go 零 CGO SQLite 驱动 `modernc.org/sqlite`（`v1.63.0`），本机配置与会话绑定采用私有目录原子文件读写（`privatefs`），结构化日志基于标准库 `log/slog`。
   - **Web 前端**：工作台（`/workbench/`）与只读观察页（`/observe/`）采用原生 HTML、CSS 与 ES Module JavaScript，不引入前端框架、打包器或外部 CDN/字体/图标库；JS 单测使用 Node.js 24 内置 `node:test`。

2. **Server 与 Daemon 逻辑隔离，支持同机部署或分开部署**
   - Server 与 Daemon 在进程职责、鉴权身份与数据存储上完全逻辑隔离：两端各自维护独立的 SQLite 数据库（`server.db` 与 `daemon.db`）和目录边界，不共享文件系统或跨库事务，跨端统一通过 `/v1/collab/*` HTTP 轮询、认领与事件回执推进协作状态（`http_fallback=true`）。Daemon 的 WebSocket 长连接同时用于保活和经协商启用的尽力工作提示。提示只触发提前扫描，HTTP 保留全部状态推进职责。
   - 部署形态上既支持通过 `connie up` 在同一台机器上受管拉起回环 Server 与本地 Daemon，也支持将 `connie server` 独立部署运行，再由另一台机器或独立环境的 `connie daemon run --server <origin>`（及 CLI `connie login` / `CONNIE_SERVER`）通过显式 HTTP/HTTPS 地址远程接入。

3. **Router 运行机制**
   - **怎么运行**。Router 是项目的协调会话。项目需要 Router 时，Server 排入启动请求，Daemon 领取后在独立的 `router-home` 中启动后台 Codex。默认模式 `app-server` 会维持同一个会话，处理工作台消息并把最终回复写回会话流。可选模式 `exec` 每轮启动一次 Codex，由 Daemon 执行该轮返回的协作操作。Router 通过协作工具查询项目、派发任务和跟进结果。
   - **能做什么**。Router 的协作操作范围限于当前项目和本次启动授权。Daemon 代办受管 Router 的工具和 CLI 请求，使用与当前认领绑定的短时 Server 凭据，并在后台续签。默认模式可以执行 Shell 命令和写入自己的工作目录，出站网络权限覆盖本机回环地址、内网和公网。选用 `exec` 时，沙箱为只读，Shell 工具和沙箱网络均关闭。默认模式的 Shell 命令可通过本机工作台会话流申请在沙箱外执行，默认逐次审批。
   - **怎么恢复和结束**。重启后，Daemon 会核对项目授权和原 Codex 线程。核验通过后，`app-server` 可接回原会话，继续处理仍在排队的消息。无法确认原会话状态时，项目保留待确认状态。项目任务结清后，Router 可以结束项目，Daemon 随后释放会话占用的名额。每个 Daemon 最多同时托管 3 个活跃 Router。详见 [重启后恢复策略](daemon.md#重启后恢复策略)。

4. **Worker 运行机制**
   - **怎么加入和接任务**。受控 Worker 由 Connie 托管。Router 申请新建后，用户在工作台审批，授权绑定本次申请的用途、Agent 和工作目录。批准后，Daemon 才会启动并接入一个无终端窗口的后台 Codex 会话，再自动认领和启动派给它的任务。用户也可以把现有的 Codex、Claude Code 或 TRAE CLI 会话接入为自主 Worker，由会话自己看收件箱、领任务和汇报。自主 Worker 可以领取派给自己的任务，原会话的当前目录可以在项目范围外。执行任务时沿用原会话的沙箱及命令审批。自主 Worker 加入后，Daemon 会在后台通知 Router。已由 Connie 打开的受控 Codex 会话也可以接入项目。
   - **能做什么**。Router 经审批启动的后台 Worker 可以执行 Shell 命令、访问出站网络并写入批准的工作目录。通过 `connie session open` 打开的受控会话使用关闭 Shell 和网络的只读沙箱。Daemon 每次只给它运行一个任务，可以转达调整或请求中断。自主 Worker 沿用原会话的运行权限。领取前，Daemon 核对会话登记的工作目录，Server 确认任务范围属于当前项目。两种 Worker 都通过各自的收件箱接收消息，标记已读和领取任务是两个操作。详见 [收件箱与会话提醒](architecture.md#收件箱与会话提醒)。
   - **怎么审批命令**。后台 Worker 在执行已绑定任务时可以发起命令申请。Router 可以拒绝或转交用户，审查超时后自动转交。用户可以批准本次，或为该 Worker 的当前会话启用始终批准。授权仅保存在该会话的内存中，跨任务生效，且每次放行都要核验任务和成员绑定。项目「设置」提供撤销入口。
   - **回环身份限制**。Worker 命令卡复用本机工作台。能以工作台身份访问回环接口的本机进程，可能在申请转交后代为批准本次或启用该 Worker 会话的始终批准。补齐用户身份验证时，需要把单次审批证明绑定到具体项目、Worker、任务和命令，把始终批准的证明绑定到用户明确授权的受管 Worker 会话。
   - **怎么完成、恢复和退出**。受控任务结束时，Daemon 根据 Codex 提供的运行记录确认任务已经停止，并上报结果。重启后，Daemon 会尝试接回原来的受控会话。上一项任务状态无法确认时，该会话暂缓执行新任务。自主 Worker 自己报告任务结果。收到取消通知时，由原会话停止任务并报告结果。成员申请退出时，已认领的任务结清后才完成退出。

## Router 命令审批暂不验证用户身份

- **当前决定**。会话流提供拒绝、批准本次和本会话始终批准。审批 ID 只能消费一次，待处理请求两分钟后过期。本会话始终批准仅保存在当前活跃 Router 绑定的内存中，对后续回合的 Shell 命令申请也生效。可在项目的「设置」页撤销，关闭或更换 Router 绑定、重启 Daemon 后自动失效。
- **接受的风险**。受管工作台基于回环请求识别本机用户。Router 可以访问该接口，可能自行确认它发起的请求，让命令在沙箱外以 Connie 进程的本机账户权限执行。Router 也可能自行开启本会话始终批准，在该绑定的剩余生命周期内自动放行后续命令。回环请求无法判定操作是否由用户本人提交。
- **后续要求**。在页面内验证用户身份，由服务端将验证结果绑定到当前项目和当次命令，或绑定到用户明确授权的当前 Router 会话。在验证证明来自实际用户且无法由 Router 自行取得或伪造时，才授予相应权限。
