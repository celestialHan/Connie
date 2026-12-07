# Server 模块设计

本文说明 Connie 协调服务端（`internal/server/` 与 `web/assets.go`）在当前代码中的模块组成、HTTP 分层、协作状态机（Collab v1）、模拟任务信封状态机（F1）、只读观察页与飞书回调校验实现。跨组件整体视图见 [architecture.md](architecture.md)，CLI 命令与启动参数见 [cli.md](cli.md)，本机守护进程与宿主逻辑见 [daemon.md](daemon.md)，数据库表与字段见 [storage.md](storage.md)。

## 模块边界与启动装配

服务端负责鉴权、空间/成员/任务/认领/审批状态机、事件水位推进、用户态响应脱敏，以及服务端 SQLite、制品目录与配图目录持久化；不直接拉起本地 Agent 进程，也不跨端共享数据库或本机目录。

`internal/server` 管理进程启动与装配。`handler` 处理 HTTP 路径、鉴权入口和编解码，`service` 执行状态机和跨领域事务，`dal` 集中管理 SQL、制品与配图存储。`model` 定义共享数据，`httpx` 处理服务端 HTTP 错误、请求头和路径校验。正式域按 `space`、`member`、`task`、`im` 组织，模拟契约独立归入三层各自的 `mock` 子包。

```mermaid
flowchart TB
  subgraph Boot["启动装配与配置校验"]
    APP["server.Run (internal/server/server.go: 参数解析 / stdin 门禁 / 管理辅助入口 / httpErrorLog)"]
    CFG["ParseConfig (internal/server/handler/config.go: 全量严格 JSON 解码与凭据冲突预检)"]
    OPEN["handler.Open (internal/server/handler/store.go + dal/sqlite.go 与 dal/collab_store.go: 生成 serverEpoch / 制品和配图目录写探针 / 单事务建表与重启降级)"]
    APP --> CFG --> OPEN
  end

  subgraph HTTPLayers["HTTP 接入与路由"]
    HTTP["标准库 http.Server（监听与连接管理）"]
    CHI["顶层 chi（登记并匹配全部 HTTP 入口）"]
    MANAGED["受管停机与宿主模式"]
    STATIC["工作台与观察页静态资源"]
    HEALTH["健康检查（受管实例证明 → SQLite 和目录探针）"]
    HTTP --> CHI
    CHI --> MANAGED
    CHI --> STATIC
    CHI --> HEALTH
  end

  subgraph Domains["正式业务、测试契约与暂留观察域"]
    COLLAB["Collab v1 与 Workbench 域 (handler 与 service: space / member / task)"]
    F1["F1 任务信封与模拟域 (handler/mock → service/mock → dal/mock)"]
    OBS["暂留只读观察域 /observe/v1 (handler/observer*.go 与 dal/observer.go)"]
    FEISHU["飞书回调校验库方法 (handler/im 与 service/im，未挂路由)"]
  end

  subgraph Infra["持久化与日志基础设施"]
    SDB[("Server SQLite (server.db: MaxOpenConns(1) · collab_* 表组 | task / agent / artifact / feishu_nonce)")]
    ATTACHMENTS[("聊天附件目录 (--message-attachments: attachment-* 0400 + os.OpenRoot 校验)")]
    BLOB[("F1 制品目录 (--artifacts: blob-* 0400 + os.OpenRoot 校验)")]
    SLOG["结构化脱敏日志 (internal/pkg/slogx 与 Server 领域日志适配)"]
  end

  OPEN --> HTTP
  CHI --> COLLAB
  CHI --> F1
  CHI --> OBS
  COLLAB --> SDB
  COLLAB --> ATTACHMENTS
  F1 --> SDB
  F1 --> BLOB
  OBS -. "ReadOnly Tx (source_kind=production)" .-> SDB
  FEISHU --> SDB
  COLLAB --> SLOG
  F1 --> SLOG
  FEISHU --> SLOG
  APP --> SLOG
```

### 启动参数与受管门禁

`connie server`（或 `connie server run`）的命令行标志清单与解析约定以 [cli.md](cli.md#元命令与进程入口) 为准。`--artifacts` 和 `--message-attachments` 均为必填，解析后须指向不同目录。服务端进程内部启动门禁与初始化流程如下：

- **受管模式门禁**：当 `CONNIE_MANAGED_INSTANCE` 非空时，校验该变量与 `--managed-generation` 均为 64 位小写十六进制串，设 `umask(0077)` 并阻塞读取标准输入单字节门禁 `0x01`（失败以 `startup_cancelled` 退出）。若同时设置 `CONNIE_MANAGED_LOG`，日志写入受管轮转文件（见 [daemon.md](daemon.md#状态查询健康诊断与日志白名单)），否则默认输出到 `stderr`。
- **配置全量预校验（`ParseConfig`）**：打开存储前先严格校验 `mock`、`fixture_bearer`、`executors`、`mock_sources`、`artifact_media_types` 必填项及 `collab_credentials`、`confirmation_ttl_seconds`（默认 `600`，范围 `1..1800`）、`input_seeds` 可选项，拒绝重复执行端/Agent、重叠凭据摘要及超限（`> 32 MiB`）或非白名单类型的输入种子。
- **单实例初始化（`handler.Open`）**：生成随机 `serverEpoch`，以 `0700` 创建 `--artifacts` 和 `--message-attachments` 目录并执行写删探针，以单连接（`MaxOpenConns(1)`）打开 SQLite 并在单事务内完成 F1 建表、`task.source_kind` 迁移、`agent` 注册同步、`collab_*` 建表及在途状态恢复降级（见 [storage.md](storage.md#存储字段设计)）。`server.Run` 另承载 `--check-pidfd` 等六个隐藏的内部诊断辅助入口，见 [cli.md](cli.md#隐藏内部诊断仅测试覆盖与兼容入口)。

### HTTP 处理器分层与连接级防护

`http.Server` 配置 `ReadHeaderTimeout=5s`、`ReadTimeout=2m`、`WriteTimeout=2m`、`IdleTimeout=1m`，运行时错误经 `httpErrorLog` 统一脱敏记为 `http.runtime_error`。

- [顶层 chi 路由](../../internal/server/handler/http.go) 按转义后的路径匹配。分别登记 `/observe/v1`、`/v1/collab` 及各自的子路径，并保留 API 响应的 `Cache-Control: no-store` 和 JSON 错误格式。
- [受管入口](../../internal/server/handler/managed.go) 在受管模式下启用。`POST /_connie/shutdown` 和 `GET /workbench/host.json` 匹配后按完整 `RequestURI` 核对，带查询串或仅带问号的请求按未命中处理。停机入口验证挑战与 HMAC 后触发 10 秒优雅停机，宿主模式入口返回 `host_mode`。
- `GET /healthz` 在受管模式下收到合法挑战时，先附加 `X-Connie-Instance` HMAC 证明，再执行 SQLite `PingContext` 及制品和配图目录的写删探针。
- [静态资源](../../web/assets.go) 将观察页和工作台的嵌入资源白名单逐项登记为精确路径。仅接受无查询串和请求体的 `GET`，响应保留 CSP、`Cache-Control: no-store`、`nosniff` 和 `no-referrer`。工作台 HTML 的 CSP 允许加载同源图片。
- 仅在 `mock=true` 时登记 `/fixture/feishu`、`/fixture/tasks/*`、`/v1/poll`、`/v1/events` 和 `/v1/artifacts/*`。模拟业务处理前拒绝观察页 Cookie `__Host-connie_observer`。其余未命中的 `/fixture/` 和 `/v1/` 子路径也沿用该 Cookie 隔离规则。

WebSocket 升级时 Gorilla 清除 `Hijack` 继承的 HTTP 截止时间。升级后的读写截止时间由帧循环管理。停机时 Server 关闭内存 Hub 中的连接。

## 协作协议面（`/v1/collab` 与 `/v1/collab/workbench`）

顶层 chi 匹配协作入口后，将请求交给 [`serveCollab`](../../internal/server/handler/collab_http.go)。所有协作响应附 `X-Connie-Server-Epoch: <serverEpoch>`；`GET /v1/collab/wake` 是废弃的全局入口占位，保留原 `409 not_ready`、`message`、`ws_wakeup=false` 和 `http_fallback=true`。该响应仅描述此入口。

- **路由登记**。[`registerCollabRoutes()`](../../internal/server/handler/collab_routes.go) 按声明顺序将各路径和方法对应的条目追加到有序列表。表长取实际条目数 `len(collabRoutes)`，登记时无需指定绝对槽号。迁移时保留了既有 86 条接口的顺序，新增接口追加到表尾。签发角色令牌时仍按表序生成 `commands` 列表。`model.Route.Path` 在对外表示和令牌中沿用 `:param` 格式，构建 chi 匹配表时转换为 `{param}`。
- **HTTP 匹配**。`/v1/collab` 请求先经 `httpx.EscapedSegments` 校验路径段，再由 `github.com/go-chi/chi/v5`（`v5.5.0`）按方法和路径匹配。路径存在但方法不匹配时，匹配层返回 `405 method_not_allowed` 对应的错误；路径不存在时返回 `404 not_found` 对应的错误。协作处理器先计算匹配结果，再检查观察页 Cookie。携带该 Cookie 的请求沿用原有的 `403` 响应，路由错误经既有鉴权流程后由 HTTP 处理层写入响应。命中后的鉴权、事务处理及 JSON 响应或升级分发仍由 `serveCollab` 负责。
- **HTTP 服务与 WebSocket 升级**。服务端继续使用标准库 [`http.Server`](../../internal/server/server.go)。chi 匹配 `GET /v1/collab/daemons/{daemon_id}/connect` 后，现有 [Daemon 连接处理器](../../internal/server/handler/collab_hub.go) 校验凭据并使用 `gorilla/websocket` 完成升级。

```mermaid
flowchart LR
  REQ["/v1/collab/* 请求"] --> CCHK["路由匹配 → 观察 Cookie 检查 → 回环 Workbench 判定与请求体解码"]
  subgraph Tx["SQLite 单写事务"]
    AUTH["1. authenticate (引导/短时凭据或回环 user)"]
    PATH["2. authorizePath (空间/目录范围/命令白名单)"]
    IDEM["3. collab_request 幂等核对与写入"]
    EXEC["4. apply 推进状态机与 collab_event"]
    AUTH --> PATH --> IDEM --> EXEC
  end
  CCHK --> AUTH
  CCHK -->|"Daemon connect"| WS["校验 Daemon 引导凭据 · 101 升级 · Ping/Pong"]
  EXEC --> RED["user 角色提交后 redactUserResponse 脱敏"]
  RED --> RESP["JSON 响应 + X-Connie-Server-Epoch"]
```

### 角色鉴权、短时凭据与幂等重放

- **引导凭据与短时角色凭据**：
  - `user` 与 `daemon` 引导凭据由配置 `collab_credentials` 提供 `bearer_hash`，内存不保留哈希键；`daemon` 绑定 `daemon_id`、`owner_id` 与授权 `scope`。
  - `router` 与 `worker` 30 分钟短时凭据仅能由 `daemon` 调 `POST /v1/collab/tokens` 签发，明文由 `HMAC-SHA256(daemon_secret, ["token", nonce])` 派生；`collab_token` 仅以明文 SHA-256 为主键，`collab_request` 仅存 `nonce` 供同一控制端重放重算，数据库不存可逆 Bearer。
  - `worker` 凭据强制绑定当前 `server_epoch`：创建空间凭据绑定 `create_request` 与 `scope`；受控凭据绑定 `membership_epoch` 与 `attach_proof_hash`（任务凭据另绑定 `task_id` 与 `claim_id`；若原生 Worker 已退出且省略 `attach_proof_hash` 为落盘结果补签，服务端核对同控制端历史签发记录并收窄命令为仅 `spaces/:space/tasks/:task/reports`）；自主凭据绑定 `membership_epoch` 与登记授权，过期或 `server_epoch` 变更返回 `403` 及 `X-Connie-Credential-Stale: true`。
  - `router` 凭据绑定空间最新活跃 `wake` 认领（`claimed`/`started` 且 `rewake_required != true`）、`router_epoch` 与已绑定的 `session_id`。
- **回环工作台免密用户态（`/v1/collab/workbench/*`）**：仅当监听套接字本身绑定 `127.0.0.1` 或 `::1`（由 `WorkbenchListenerContext` 记录）、`Host` 为回环主机名且未带 `Authorization` 头时，注入 `{"role":"user","subject":"local-user"}`；`POST` 请求另须携带唯一同源 `Origin` 且无 `Sec-Fetch-Site: cross-site`。
- **项目删除**由所有者提交 `POST /v1/collab/workbench/spaces/{space_id}/delete`。服务端在同一事务记录删除时间、退役认领、解除成员绑定并撤销尚未消费的审批。已认领的任务或尚未完成挂载的 Worker 启动会暂时阻止删除，所有者可重试同一请求。删除后，同一 Daemon 可通过 `cooperative-membership` 查询已解除的旧绑定。查询仍校验原控制端授权、会话、登记摘要和成员代次。
- **项目改名**由项目所有者通过 `POST /v1/collab/workbench/spaces/{space_id}/rename` 或用户态镜像 `POST /v1/collab/spaces/{space_id}/rename` 提交 `request_id` 和 `name`。创建项目与改名均沿用成员展示名的 NFC 归一化、首尾空格处理与脱敏校验。请求形状不正确时返回 `400 invalid_request`，名称不可用时返回 `400 invalid_display_name`。成功返回 `200` 和更新后的 `user_space`。相同请求重放返回原结果，同一请求 ID 携带不同正文返回 `409`。非所有者返回 `403`，项目不存在返回 `404`。Router 的会话名称和展示名保持原值。读取只有旧 `goal` 字段的记录时将其映射为 `name`，保存记录时移除旧字段。对外仅提供 `name`。
- **Router 改名**由项目所有者通过 `POST /v1/collab/workbench/spaces/{space_id}/router/rename` 或用户态镜像 `POST /v1/collab/spaces/{space_id}/router/rename` 提交 `request_id` 和 `session_name`。沿用 Worker 改名的名称归一化、脱敏校验和幂等规则，名称不可用时返回 `400 invalid_display_name`。成功返回 `200` 和更新后的 `user_space`。两个空间详情接口的用户投影均可读取 `space.session_name` 和 `space.display_name`，两者在空间记录中同步存储，表示成员列表里的 Router 名称。项目名称取 `name`。旧记录的 Router 名称字段可缺省，工作台默认显示「Codex」，模拟模式显示「模拟 Agent」。
- **Worker 改名与删除**由项目所有者提交 `POST /v1/collab/workbench/spaces/{space_id}/workers/{worker_id}/rename` 或 `POST /v1/collab/workbench/spaces/{space_id}/workers/{worker_id}/delete`。带用户凭据的调用方可使用去掉 `/workbench` 的对应接口。两条接口都要求 `request_id`，同一接口及目标的相同请求重放返回缓存的 `200` 响应。只有项目内的 Worker 可作为目标。调用方无权访问项目或 Worker 属于其他项目时返回 `403`，目标不存在时返回 `404`。
  - 改名请求额外携带 `session_name`。服务端复用 `NormalizeDisplayName` 执行 NFC 归一化、去首尾空格和字符校验，限制为 64 个码点、256 个 UTF-8 字节，再经 `safeCollabName` 脱敏校验。名称无效或无法安全展示时返回 `400 invalid_display_name`。成功时将名称同时写入 `session_name` 和 `display_name`，返回更新后的公开成员投影。对已移除成员提交新的改名请求时返回 `404`。
  - 删除请求只需 `request_id`，成功返回 `{worker_id, deleted: true}`。目标仍有已认领未结任务，或项目存在尚未完成挂载的启动时，返回 `409 not_ready`，结束后可用同一请求重试。事务内将成员置为 `detached`、递增成员代次并记录 `removed_at`，撤销该成员可取消的队列和关联的未消费审批，随后按现有规则收敛项目状态。成员列表过滤 `removed_at`，成员主动 `detach` 后仍可作为离线成员显示。已移除成员再次删除直接返回成功。
  - 同一删除事务写入面向 Router 的 `worker_removed` 后台通知，内容包含列表展示名和 `worker_id`。通知以 `notification_only`、`delivery_state: queued` 进入 Daemon 投递队列，沿用 Router 唤醒规则。删除请求在事务提交后返回，无需等待投递回执或 Router 回复。工作台会话流忽略该通知。
- **范围收敛与持久幂等（`collab_request`）** 校验目录与动作的 `narrower` 子集约束及凭据的 `commands` 白名单。所有 `POST` 请求必须携带 `request_id`，JSON 请求体上限为 1 MiB。带图消息使用独立的 multipart 总上限，JSON 元数据仍受 1 MiB 限制。写请求按主体摘要、路由参数与 `request_id` 持久去重。同键同内容返回原响应并复核有效态。同键不同内容对自主请求返回 `409 request_conflict`，其余返回 `409 conflict`。成员状态查询每次读取当前绑定。

### Daemon WebSocket 保活

`GET /v1/collab/daemons/{daemon_id}/connect` 在 SQLite 事务外处理。Server 先阻断观察页 Cookie，再验证 `Authorization: Bearer <daemon_token>` 所指向的有效 Daemon 引导凭据及其 `daemon_id`。握手拒绝查询串、请求体和子协议头。成功返回 `101 Switching Protocols`，并附 `X-Connie-Server-Epoch`。

内存 Hub 按 `daemon_id` 保存连接及最近一次接受的握手序号。同 ID 的更新握手替换并关闭旧连接。即使连接已断开，序号小于或等于最近接受序号的握手仍被拒绝。替换和拒绝均使用 `4002 daemon_replaced`。凭据到期关闭对应连接（`4004 credential_expired`），停机关闭所有连接（`4005 service_shutdown`）并清空已接受的序号。Server 每 20 秒发送 Ping，收到 Pong 后将读截止时间延后 60 秒，Ping 写超时为 5 秒。握手和断连使用协作请求日志，通过 `daemon_id_hash` 关联。

Server 启动配置 `collab_ws_wakeup` 默认关闭。受管部署在 `$CONNIE_HOME/config/server.json` 配置此布尔值，独立部署使用当前 Server 配置文件。重启 Server 应用修改。启用后，Server 在请求仅带一个 `X-Connie-Wakeup-Version: 1` 时于 101 响应回显该头。缺头或版本不支持时连接继续保活。当前连接协商成功且本代 Daemon 已申报支持时，Server 可发送单向文本帧 `{"type":"work_available"}`。每个连接合并保留一个待发标记。写循环优先发送到期的 Ping，提示也使用 5 秒写超时，写失败进入连接故障处理。读限制为 1024 字节。客户端数据帧没有业务语义。开启时，返回 `ws_wakeup=true` 的能力幂等回放在事务提交后仅为本代 Server 的内存 Hub 补建缺失的 Daemon 声明（例如重启后）。本代已生效的声明优先，包括停用声明。

工作台的 `activity_state` 只返回 `online` 或 `offline`。自主协作和受控成员处于 `attached` 或 `detaching` 时，跟随所属 Daemon 的 WebSocket 连接状态。连接健康时返回 `online`。心跳失败或意外断开后立即返回 `offline`，从 Server 检测到失效起满 30 秒且仍未重连时才附加 `activity_reason: daemon_unreachable`，成员记录保留。重连或同 ID 替换成功后恢复在线并清除计时。已 `detached`、未知挂载状态、缺少 Daemon 标识、从未连上、认证失败、凭据到期或服务关机重启时，返回离线且原因缺省。

### 空间、成员与唤醒状态机

- 用户创建入口为 `POST /v1/collab/workbench/spaces` 和 `POST /v1/collab/spaces`。请求只接受 `request_id`、`name`，携带 `scope` 返回 `400 invalid_request`。Server 从配置中按 `owner_id = auth.subject` 选择未过期 Daemon 凭据，以 `(daemon_id, scope)` 去重。无绑定或有多个绑定时返回 `409 not_ready`。唯一绑定提供内部 `daemon_id` 和 `scope`，`owner_id` 与 `initiator` 均取 `auth.subject`，状态为 `ready`。
- 用户创建返回 `201` 和公开 `user_space`（`project_id = space_id`）。两个入口共享幂等记录，同主体、同 `request_id`、同请求体返回原结果，修改请求体返回 `409 conflict`。Worker 继续使用基础入口，必须提供授权范围内的 `scope` 并匹配凭据绑定的 `create_request`，成功返回内部 `space`。

```mermaid
stateDiagram-v2
  [*] --> awaiting_attach : POST /spaces
  awaiting_attach --> ready : 首个成员挂载
  ready --> awaiting_attach : 成员全部退出且无在途任务
  ready --> running : 认领 wake 或受控 task
  running --> waiting_user : decisions / 受控 questions / blocked
  waiting_user --> running : 新认领或恢复运行
  running --> awaiting_attach : 在途任务归零且无 attached 成员
  waiting_user --> awaiting_attach : 在途任务归零且无 attached 成员
  running --> unknown : Server 重启或认领上报 unknown
  waiting_user --> unknown : Server 重启或认领上报 unknown
  unknown --> running : 任务与 Router 对账恢复且仍有在途任务
  unknown --> ready : 对账完成且存在 attached 成员
  unknown --> awaiting_attach : 对账完成且无 attached 成员与在途任务
  ready --> finished : POST /finish (无未结任务)
  running --> finished : POST /finish (无未结任务)
  waiting_user --> finished : POST /finish (无未结任务)
```

- **空间并发上限**：每个 `daemon_id` 处于 `running`、`waiting_user`、`unknown` 的空间总数上限为 `3`；`POST /spaces/:space/finish` 提交后将空间全部 `wake` 认领置为 `completed`。
- **项目引导**：创建空间时在同一事务内写入一条带 `router_intro` 标记的 Router 欢迎消息。工作台在新项目会话首次打开时延迟约一秒显示。宿主启动和用户消息投递沿用各自的流程。
- **用户创建空间**：服务端在同一事务内保存 `ready` 空间并排入 Router 的 `wake` 工作项。用户可在 Router 启动期间发消息，投递在 Router 就绪后进行。旧版创建后停在 `awaiting_attach` 的用户空间，在下一条 PMO 消息入队前补发一次唤醒。
- **受控成员挂载（`POST /spaces/:space/attachments`）**：当前仅开放 `tool="codex"`（`claude_code` 返回 `409 not_ready`），要求 Daemon 已申报 `bind_existing`、`input_busy`、`exclusive_turn` 与 `codex`，且 `SHA256(attach_proof)` 匹配凭据；同一 `(daemon_id, tool, session_id)` 至多一个非 `detached` 成员，重挂载递增 `membership_epoch`。
- **发起人唤醒与成员退出**：`POST /spaces/:space/wake` 仅限已挂载的空间 `initiator` 在 `ready`/`running` 下调用（若前序 Router 尚未 `completed` 则置 `notification_only=true`）。`POST .../detach` 在仍有已认领未结任务时置 `detaching`（任务清空后自动转 `detached`），否则直接置 `detached`。

### 工作分页、认领事件与受控任务结算

新工作或既有工作变为可认领时，服务层按空间归属收集目标 Daemon。HTTP 和项目 IM 事务均在提交成功后将目标交给本进程 Hub。Hub 只更新内存标记，业务响应无需等待 WebSocket 写入。提示可丢失，工作分页、认领和回执继续通过 HTTP 推进。

| 提交挂接点 | 覆盖的变化 |
| --- | --- |
| 协作工作事件写入 | 用户建项目、显式 wake、空闲 Router 再唤醒，Spawn 手动或自动批准，受控派单、引导、取消，以及面向 Daemon 的消息、回复、结果、成员和审批通知。项目 IM 和工作台消息复用相同路径。 |
| 空间状态保存 | 空间进入 ready 后的既有 wake，Router 并发名额释放后其他 ready 空间的既有 wake，空间恢复为 ready 或 running 后排队中的受控任务。 |
| 受控任务结算和成员重新挂载 | Worker 占用释放后或成员重新挂载后，已有排队任务可以认领。 |

挂接点只收集目标 Daemon，同一事务中的目标去重。纯自主 Worker 收件箱事件、投递回执和只供历史展示的事件不产生提示。首期按接收方连接在当前 Server 进程内处理。跨实例部署、代理对协商头的透传以及废弃 GET wake 的外部调用方尚待核验。

#### 工作扫描与分块读取（`GET /daemons/:daemon/work`）

Daemon 传 `after` 与可选 `limit`（默认 `50`，`1..100`）或 HMAC 签名的续页 `cursor`：
1. 首请求锁定当前 `(daemon_id, owner_id)` 最大游标 `Upper`，联合三类记录按 `cursor` 升序输出：`cursor > max(Position, After)` 的非 `spawn` 事件、`cursor <= After` 内未认领且非纯通知的 `task`/`wake`、以及已 `approved` 未过期且 `launch_state='not_started'` 的 `spawn`（现场注入 HMAC `approval_ticket`）；自主成员专属事件不进入 Daemon 工作页。
2. 事件扫完后，尾部按 `claim_id` 升序附加该控制端未结的受控 `collab_claim` 供对账恢复。
3. 单页预算 `256 KiB - 4 KiB`；超大单条替换为 `detail_cursor`，由 Daemon 按 `96 KiB` Base64 分块拉取并校验全文 `length` 与 SHA-256 `digest`。仅当 `scan_complete=true` 时推进 `checkpoint_after`。

#### 受控 Worker 审批与票据消费

- Router 调 `POST /spaces/:space/spawns` 创建 30 分钟有效的启动记录并计算 `CollabSpawnBinding` 摘要。同一事务内记录 `spawn_requested`。默认状态为 `pending`。空间开启 `auto_approve_spawn` 时，服务端直接置为 `approved` 并生成常规启动通知，两个事件带 `auto_approved: true`，工作台据此跳过审批卡。
- 用户经 `GET /approvals` 查看待批项（惰性过期超时项），经 `POST /approvals/:spawn` 校验 `binding_hash` 提交 `approve`/`reject`（超时先落盘 `expired` 再返回 `410`）。批准后写入 `notice:<work_id>`，可同时提交 `auto_approve_spawn: true` 保存空间偏好。空间所有者可经 `POST /spaces/:space/spawn-auto-approval/enable` 开启偏好，或经 `POST /spaces/:space/spawn-auto-approval/disable` 关闭偏好。工作台设置在「每次确认」和「始终确认」之间切换时调用对应的 `/workbench` 镜像。两条接口仅接收 `request_id`，返回 200 以及 `space_id` 和更新后的 `auto_approve_spawn`。偏好仅影响后续申请。已有待批项继续由用户处理，已批准票据按原有规则消费和过期。
- Daemon（须具备 `background_spawn` 与 `orphan_reconcile`）认领 `spawn` 后调 `POST /spawns/:spawn/consume` 校验 `approval_ticket`、`binding_hash` 与 `daemon_instance_id`，首次消费置 `launch_state='claimed'` 并返回 `launch_id`（`granted`）；随后依次上报 `started`（记录 `session_id`）与 `bound`（核验已挂载 `worker_id` 后结案）。
- 工作台日志在每个 Worker 启动认领的首条有效 `started` 或 `bound` 事件中透出 `spawn_id` 和可展示的 `session_name`。工作台据此展示一次启动通知。
- 受控 Worker 的 `bound` 回执通过验证后，同一事务写入一条 `worker_ready`。Router 从收件箱读取 `spawn_id`、`worker_id` 和可用的 `source_item_id`，核对原请求和已有派单。回执重放沿用认领事件的幂等处理。

#### 认领事件与受控任务结算

- **派发与认领**：`POST /spaces/:space/tasks` 创建 `accepted`（`queued=true`）任务；Daemon 调 `POST /claims` 认领（要求 `input_busy=false`、`exclusive_turn=true` 且该 Worker 无其他在途已认领任务）。若认领前已收到 `cancel`，携带 `revoked_before_start=true` 直接结算为 `cancelled`，而重放未启动的原认领则返回 `409 task_cancel_pending`。
- **认领事件流（`POST /claims/:claim/events`）**：按 `claim:<id>` 流从 `seq=1` 连续推进 `started`、`bound`、`stopped`、`unknown`、`failed`、`resumed`、`cancel_ack`、`reconcile`。未产生 `turn_id` 时可凭 `failed(not_started=true)` 结算（已请求取消则置 `cancelled` 与 `revoked_before_start=true`）；`started` 绑定 `turn_id` 进入 `running`；`stopped` 或终态 `reconcile` 核验 `(task_id, claim_id, session_id, turn_id)` 后置终态、`execution_stopped=true` 及认领 `completed`。
- **任务报告与双事实对账（`POST /spaces/:space/tasks/:task/reports`）** 按 `task:<id>` 流连续写入 `progress`、`blocked` 或 `result`。受控任务的 `result` 可省略 `seq`，由 Server 核对原生轮次后在同一事务中分配下一序号。结果引用的制品必须已上传（单件上限 32 MiB，单任务上限 64 MiB 和 256 件）。提交结果会标记 `result_received=true` 并发出 `result_available`。若结果和原生停止证据的终态不一致，保留双份记录并置 `result_conflict=true`。
- **PMO 会话配图**：`POST /v1/collab/spaces/{space_id}/messages` 与工作台镜像兼容原 JSON `{request_id, text}`；带图时提交 `multipart/form-data`，`message` 字段装 JSON `{request_id, text?}`，重复的 `images` 部件装按序排列的原始图片。空文本须搭配至少一张图。服务端按文件头识别 PNG、JPEG、GIF、WebP，忽略文件名。每条至多 4 张，单张最多 4 MiB，合计最多 8 MiB，请求总上限为 9 MiB + 64 KiB。消息幂等比较包含图片的顺序与字节 SHA-256。原图先在事务外校验并落盘。图片元数据及文件引用与消息事件、投递、幂等记录在同一 SQLite 事务提交。幂等重放、冲突或明确失败时删除本次暂存文件。已写入引用且提交结果含糊时保留文件。
- **读取配图**：`GET /v1/collab/spaces/{space_id}/messages/{message_id}/images/{image_id}` 向空间所有者和受空间授权的绑定 Daemon 返回原始图片，工作台镜像只面向用户。消息响应、会话日志和 Daemon 工作项携带图片元数据。查无配图记录时返回 404。记录对应的文件缺失或校验失败时返回 `503 unavailable`。
- **消息与投递回执**：用户发文字、图片或图文消息（`/messages`）或以文字回复问题和决策（`/inbox/:item/replies`）。Router 可回复用户消息和 Worker 提问（`/messages/:item/replies`），也可直接给 Worker 发消息（`/workers/:worker/messages`）。Daemon 向 `/daemons/:daemon/receipts` 提交宿主回执。

### 协作收件箱

```mermaid
flowchart TD
  R["Router<br/>Worker 提问、用户消息、决策回复、Worker 就绪、任务结果通知"]
  W["Worker<br/>任务、消息、回复、引导、取消"]
  R -->|"GET /spaces/:space/inbox"| RA["核验当前项目的 Router 凭据和认领"]
  W -->|"GET /spaces/:space/workers/:worker/inbox"| WA["核验项目、成员身份和代次<br/>任务凭据限于当前任务"]
  RA --> H["共用收件箱处理器"]
  WA --> H
  H --> L["分页读取<br/>GET ?after=cursor"]
  H --> I["读取单条<br/>GET /:item"]
  H --> A["确认已读<br/>POST /:item/ack"]
  L --> E[("collab_event")]
  I --> E
  A -->|"每个条目只记一次已读事件"| E
```

单条读取和确认路径均接在各自的收件箱路径之后。提醒与投递回执见 [收件箱与会话提醒](architecture.md#收件箱与会话提醒)。

### 已有会话自主协作协议

自主模式（`attach_mode="cooperative"`）固定声明 `self_pull=true`、`self_report=true`，其余宿主受控能力均为 `false`（调用 `steer` 返回 `409 capability_unavailable`）：

1. **本地登记（`POST /spaces/:space/cooperative-registrations`）**。`daemon` 提交 `cs_` 逻辑会话 ID、`cwd`、`registration_hash` 与经 UAX #15 NFC 归一化的 `display_name`（最多 64 码点、256 字节）。可选 `tool` 为 `codex`、`claude_code` 或 `trae`，旧请求默认 `codex`。`collab_retained_registration` 拦截同一 `(daemon_id, session_id)` 重用历史密钥。若空间处于 `awaiting_attach`，自动推进至 `ready` 并按需补发 `wake`。
2. **成员凭据与收件箱**。通过自主成员凭据调用公共 Worker 收件箱接口，有效访问刷新 `last_seen_at`。
3. **两阶段认领准备与自报结案**：Daemon 先两次调用 `POST .../tasks/:task/cooperative-prepare` 读取并回传校验通过的 `cwd`，确认目录与成员登记一致、任务范围属于空间范围后开启 60 秒 `execution_checked_until` 窗口；成员在窗口内调 `POST .../workers/:worker/claims` 认领（单成员至多 1 项在途任务）直接进入 `running`，最终凭 `self_report`（`work_finished=true`）报告结算终态并记 `completion_basis="self_report"`。

### 重启降级与状态对账

- **启动时保守降级（`dal.InitializeCollab`）**：打开数据库时在同一事务内将非 `cooperative` 的在途 `task`/`wake`/`spawn` 认领、已认领在途任务、`launch_state='claimed'` 启动及 `running`/`waiting_user` 空间统一置为 `unknown`（`wake` 认领递增 `router_epoch`），并从 `collab_event` 回填缺失的 `result_received` 与 `execution_stopped`。
- **Router 与 Worker 分别对账**。Worker 认领上报 `unknown` 时，空间暂缓调度，已确认运行的 Router 可继续读取空间、确认收件箱消息、回写回复，以及给本项目已挂载的 Worker 发送普通消息。Router 自身失联仍会撤销旧凭据。Server 重启后，以当前 `server_epoch`、原认领和会话的已验证宿主证据恢复 Router。旧版本因 Worker 待核实写下的重新唤醒标记在启动时清理，由 Daemon 重新确认原会话。空间在任务对账完成后恢复调度。旧代次的运行证据只推进认领事件序号。

### 用户态投影与凭证脱敏

`user` 角色仅读取公开投影字段（隐去完整 `cwd` 与原生 `session_id`），成员展示名按「`session_name` -> `display_name` -> 最新绑定 `spawn.role` -> 在途任务 `title` -> `<工具> · <目录尾段>` -> `成员 #<末6位>`」推导。事务提交后，`redactUserResponse` 扫描返回文本字段，遮蔽 `Bearer ...`、按段数（兼容无段数滚动前缀哈希）匹配引导凭据，并通过主键批量关联 `collab_token` 将命中的 64 位十六进制短时凭据替换为 `[redacted]`。

## F1 任务信封与模拟入口面

F1 接口由 [模拟入口处理器](../../internal/server/handler/mock) 提供，用于模拟注入与外部执行端验证。信封解码与校验见 [model/envelope.go](../../internal/server/model/envelope.go)。整组路由仅在 `mock=true` 时挂载，关闭时普通请求返回 `404`。

- **线格式与规范化哈希（`model/envelope.go` 与 `internal/pkg/wirejson`）**：强制 `application/json`、`<= 1 MiB`、合法 UTF-8、最大深度 `16`、无重复键、安全无符号整数；按类型长度前缀编码计算 `DispatchHash` 与 `ConfirmationHash`。
- **路由与模拟边界**：
  - `POST /fixture/feishu` 与 `GET /fixture/tasks/{id}`：仅 `config.mock == true` 时挂载，错误的 `fixture_bearer` 返回 `401`，处理 `dispatch`、`confirmation` 与永久锁存的 `cancel_request`。
  - `GET /v1/poll`：校验执行端 Bearer 与已注册 `(executor_id, agent_id)`；返回 `Eligible` 任务的初始 `dispatch` 与未终态 `cancel_request`。
  - `POST /v1/events`：仅 `mock == true` 下处理模拟任务的 `status`、`result`（按 `event_seq = last_event_seq + 1` 连续推进，首次 `result` 校验已发布制品并记录 `Sender.Outcome` 回执）与不推进水位的 `sync`。
  - `POST /v1/artifacts/manifest` 与 `PUT/GET /v1/artifacts/{task_id}/{artifact_id}`：暂存 `blob-*` 校验长度（单件 `<= 32 MiB`、单任务 `<= 64 MiB`）与 SHA-256 后置 `0400`、`fsync` 并提交 `storage_key`；下载经 `os.OpenRoot` 重验长度与哈希后流式返回。

## 项目 IM 绑定

项目所有者通过 `GET` 和 `POST /v1/collab/spaces/{space_id}/im` 或对应的 Workbench 路由管理项目的一个 IM 绑定。读取返回当前绑定、已注册渠道的能力以及此用户可选择的机器人摘要。写入按用户请求 ID 去重，`provider=none` 用于取消关联。Server 管理渠道适配器的生命周期，投递和回帖都校验绑定版本。渠道凭据和专有标识的校验由适配器负责。 [IM 流程](architecture.md#im-流程)

## 只读观察页接口与飞书回调校验器

- **观察页只读 API（`/observe/v1`）**：详见 [OBSERVER.md](../../internal/server/handler/OBSERVER.md)。CLI 默认未注入策略返回 `503 observer_disabled`；宿主注入 HTTPS `Origin` 与 `Scope="production"` 后，强制直连 TLS，通过 `POST /observe/v1/session`（每分钟限 8 次失败）签发 15 分钟 `__Host-connie_observer` Cookie，提供 `GET /observe/v1/tasks`、`.../tasks/{t_id}` 与 `.../tasks/{t_id}/events` 只读快照查询（仅 `ProductionConnected=true` 时读取 `task.source_kind='production'` 行，映射为 `t_<sha256>`，快照 TTL `5 分钟`、全局内存上限 `8 MiB`）。


`(*Server).VerifyFeishu(appID, r)` 供 Go 宿主验证 HTTP 回调。当前飞书 IM 适配器通过 WebSocket 接入，Server 未挂载 HTTP 回调路由。

- 宿主从可信配置传入 `appID`。签名的 V2 投递必须匹配 `Options.FeishuApps` 中的应用、租户和 verification token。请求须为 identity 编码的 JSON POST，原始正文最多 1 MiB，JSON 对象键唯一，字符串使用有效 Unicode 标量。
- 校验 `X-Lark-Request-Timestamp`、`X-Lark-Request-Nonce` 和 `X-Lark-Signature`。签名为时间戳、nonce、EncryptKey 和原始请求正文按顺序拼接后计算 SHA-256，再转为小写十六进制。时间戳允许 ±5 分钟偏差，有效签名事件的 nonce 按应用写入 SQLite 防重放。密文先验签再解密，以 EncryptKey 的 SHA-256 为 AES-256-CBC 密钥，取 Base64 解码结果的前 16 字节为 IV。无签名的明文 `url_verification` 仅接受包含有效 token 的三字段挑战对象。 [飞书 Go SDK 实现](https://raw.githubusercontent.com/larksuite/oapi-sdk-go/v3_main/event/event.go)
- 校验器归一化 `im.message.receive_v1` 与 `card.action.trigger`。卡片动作要求已注册的应用内操作者，并通过不透明引用查找服务端已有的原始卡片、分派快照、决定、绑定摘要和有效期。验证后由调用方处理后续业务状态。

## 结构化日志与公共错误码

### 日志脱敏规范

`internal/pkg/slogx` 默认使用 `log/slog` JSON 处理器输出 `component="server"` 与固定事件名（详见 [LOGGING.md](../../internal/pkg/slogx/LOGGING.md) 与 [代码审查规范](../engineering/code-review.md#日志规范)）。F1 链路关联 `task_id_hash`、`message_id_hash`、`executor_id_hash`、`agent_id_hash`、`threadId_hash`、`turnId_hash` 与正整数 `event_seq`；Collab 链路通过 `collab.request` 记录 `space_id_hash`、`claim_id_hash`、`spawn_id_hash`、`request_id_hash`、`daemon_id_hash`、阶段（`authenticate` | `authorize` | `decode` | `transaction`）与 `elapsed_ms`，一律不写入凭据、载荷正文、本机路径或原始错误文本。

Router 或 Worker 改名和自主登记的显示名校验失败时，`collab.request` 在 `stage=transaction` 记录 `level=WARN`、`result=rejected`、`reason=invalid_display_name` 和 `http_status=400`。

### 标准 HTTP 错误映射

除观察页专用错误码外，公共错误响应结构为 `{"code": "...", "message": "..."}`：

| HTTP 状态码 | `code` | 触发条件 |
| --- | --- | --- |
| `400` | `invalid_request`、`unsupported_version`、`invalid_display_name` | JSON 语法/结构非法、路径或查询参数不合规、信封版本非 `1`、显示名归一化校验失败 |
| `401` | `unauthorized` | 缺少合法 Bearer 凭据（F1 / Fixture 入口） |
| `403` | `unauthorized` | 凭据无效/过期、跨空间/跨所有者越权、目录超出 `scope`、命令不在角色白名单（自主凭据过期另附 `X-Connie-Credential-Stale: true`） |
| `404` | `not_found` | 资源不存在，或 `mock=false` 时访问模拟入口 |
| `405` | `method_not_allowed` | HTTP 方法与路由不匹配 |
| `409` | `conflict`、`hash_conflict`、`not_ready`、`task_cancel_pending`、`request_conflict`、`result_conflict`、`event_conflict`、`sequence_gap`、`binding_conflict`、`capability_unavailable` | 幂等重放内容不一致、固定哈希冲突、前置条件未就绪、认领前已取消、事件缺序或终态冲突、自主会话绑定冲突或不支持 `steer` |
| `410` | `expired` | F1 任务确认门禁或受控 Spawn 审批已超时 |
| `413` | `too_large` | JSON 请求体超过 `1 MiB`、带图消息超过 multipart、数量或字节上限、单制品超过 `32 MiB`、单任务制品超过 `64 MiB`（或 Collab 超过 `256` 个）、自主收件项超限 |
| `415` | `unsupported_media_type` | `Content-Type`、`Content-Encoding` 或制品媒体类型不在允许集合 |
| `422` | `invalid_hash` | F1 派发内容哈希或上传制品字节长度/SHA-256 摘要不匹配 |
| `503` | `unavailable` | SQLite 事务、磁盘探针或未分类内部异常 |
