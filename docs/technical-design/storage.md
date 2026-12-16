# 存储设计

本文按当前代码实现说明 Connie 在协调服务端（Server）与本机执行及控制端（Daemon / CLI）的数据实体定义、实体关系图、存储选型及精确 SQL 表结构设计。架构全貌见 [architecture.md](architecture.md)，两端状态推进、CLI 读写边界与事务逻辑分别见 [server.md](server.md)、[cli.md](cli.md) 与 [daemon.md](daemon.md)。

## 实体定义

Server 与本机端各自维护独立的 SQLite 数据库与受限目录，两端之间不共享数据库文件或磁盘路径，仅通过 `space_id`、`worker_id`、`task_id`、`claim_id`、`spawn_id`、`work_id` 与 `session_id` 等业务标识符对账。

### Server SQLite 实体（`server.db`）

服务端在单个 SQLite 库中同时维护两组互不交叉的表集合：

1. **协作域实体（Collab v1，`internal/server/dal/collab_store.go`）**：
   - `collab_space`：协同空间记录，承载项目名称 `name`、所属 `owner_id`、绑定 `daemon_id`、目录与动作授权 `scope`、发起者 `initiator`、当前空间 `state` 及结案 `summary`。读取只有旧 `goal` 字段的记录时将其映射为 `name`，下次保存记录时写入 `name` 并移除旧字段。
   - `collab_space_im`：按 `space_id` 存储渠道 `provider`、机器人、会话、授权成员和回执选项。`(provider, bot_id, chat_id)` 唯一，`revision` 校验适配器正在使用的绑定版本。取消关联或删除项目会删除绑定。
   - `collab_worker`：空间成员记录，区分受控模式（`controlled`，`identity_source="host_verified"`）与自主模式（`cooperative`，`identity_source="local_registration"`），维护 `session_id`、`cwd`、`state`（`attached` | `detaching` | `detached`）、`membership_epoch`、`capabilities`、展示名及自主登记摘要。
   - `collab_task`：协同任务记录，关联 `space_id` 与 `worker_id`，记录指令、`scope`、任务 `state`、当前 `claim_id`、排队与取消锁存标记、原生 `session_id`/`turn_id`、结果与停止证据到达标记（`result_received`、`execution_stopped`、`result_conflict`）及自主完成依据（`completion_basis`、`self_reported_finished`）。
   - `collab_claim`：Daemon 或自主成员对工作项的认领记录（`wake`、`task`、`spawn`），维护 `claim_id`、`work_id`、认领 `state`、控制端身份摘要 `controller_grant`、`router_epoch` 与 `rewake_required` 标记。
   - `collab_spawn`：Router 发起的受控 Worker 新建审批记录，维护审批 `state`（`pending` | `approved` | `rejected` | `expired`）、`expires_at`、`binding_hash`、关联 `work_id`、`launch_state`（`not_started` | `claimed` | `started` | `unknown` | `failed`）、`launch_id` 与最终绑定的 `worker_id`。
   - `collab_event`：按全局自增 `cursor` 与流内连续 `(stream, seq)` 组织的追加事件表，统一承载工作通知（`notice:<work_id>`）、任务报告（`task:<task_id>`）、认领事件（`claim:<claim_id>`）、用户消息与各方回复（`message:<id>`、`reply:<id>`、`router-reply:<id>`、`cooperative-reply:<id>`）、投递回执（`delivery:<work_id>`）及收件箱已读确认（`cooperative-ack:<stream>`）。
   - `collab_message_attachment`：聊天附件表，保存消息及图片标识、元数据与原图相对文件名。
   - `collab_artifact`：协同任务制品表，同时保存制品元数据 JSON 与上传后的原始字节 `bytes`（`BLOB`）。
   - `collab_token`：Daemon 签发的短时角色凭据表，以凭据明文的 SHA-256 摘要为主键，保存角色、`server_epoch`、`membership_epoch`/`router_epoch`、`expires_at`、授权 `scope` 与允许的路由命令列表。
   - `collab_request`：协作 `POST` 写请求持久幂等表，按请求主体摘要、路由操作与 `request_id` 保存请求体哈希、HTTP 状态码与原始响应 JSON（签发凭据时响应仅存 `nonce`）。
   - `collab_daemon`：Daemon 通过 `/capabilities` 申报的宿主模式、工具列表与执行能力快照。
   - `collab_retained_registration`：自主协作会话已使用过的 `(daemon_id, session_id, registration_hash)` 集合，防止旧登记密钥被同一逻辑会话重用。

2. **任务信封与外围校验实体（F1 / Observer / Feishu，`internal/server/dal/mock/schema.go`、`internal/server/dal/observer.go`、`internal/server/dal/feishu.go`）**：
   - `agent`：服务端启动配置中登记的 `(executor_id, agent_id)` 白名单表。
   - `task`：F1 任务主表，保存任务主键、全局唯一来源引用 `source_ref`、所属 `(executor_id, agent_id)`、来源分区 `source_kind`（`unknown` | `fixture` | `production`）及完整序列化的任务状态 JSON（`state`）。
   - `artifact`：F1 任务制品清单表，记录制品哈希、字节长度、媒体类型、执行端本地引用 `local_ref` 与服务端已验证磁盘文件名 `storage_key`。
   - `feishu_nonce`：飞书签名回调随机数防重放表，按 `(app_id, nonce)` 记录有效窗口截止秒级时间戳 `expires_at`。

### Daemon SQLite 实体（`daemon.db`）

本机守护进程在 `$CONNIE_HOME/data/daemon.db` 中维护 11 张统一键值结构的 `STRICT` 表（`internal/local/localstore/store.go`）：

- `CollabInbox`：从 `/daemons/{id}/work` 分页拉取并去重的工作项，以及投递类条目的本机状态（如 `queued`、`dispatching`、`delivered`、`unknown`）。
- `CollabOutbox`：待向 Server 发送的认领事件与投递回执队列（含重试次数、下次尝试时间与 `quarantined` 隔离标记）；同时以固定键 `"cursor"` 保存工作扫描的完整水位 `checkpoint`、`server_epoch`、续页游标及实例归属身份。
- `CollabRouter`：按 `space_id` 记录本机托管的 Router 认领状态、会话 ID、当前事件序号 `seq`、控制授权摘要 `controller_grant` 与凭据待刷新标记。
- `CollabWorker`：按 `worker_id` 记录本机已挂载的受控 Worker 会话、空间、工作目录与当前状态。
- `CollabQueue`：按 `task_id` 记录受控 Worker 任务在本机的生命周期（`queued`、`claiming`、`starting`、`running`、`stopped`、`completed`、`cancelled`、`unknown`）、`turn_id`、取消锁存及中断发送标记。
- `CollabLaunch`：按 `spawn_id` 记录本机认领并消费批准票据后的受控 Worker 后台拉起与挂载进度（`consuming`、`starting`、`running`、`completed`、`failed`、`unknown`）。
- `CollabHost`：原生宿主持久化证据表，按 `"native:<claim_id>"` 保存 Worker 原生轮次终态与摘要（只读兼容旧键 `"task:<claim_id>"`），按 `"completion:<claim_id>"` 保存停止证据、结果报告确认及会话预留释放状态（`Completion`）。
- `LocalSession`：保存通过 `open_session` 拉起的本机受控会话记录（键 `<session_id>`），以及通过 `attach_cooperative`/`start_cooperative` 登记的自主成员绑定（键 `"cooperative:<session_id>"`）。
- `LocalClaimRecovery`：保存最近一轮工作扫描返回的本控制端在途认领快照。
- `LocalEvent`：保存已获 Server 确认的 Outbox 发送水位回执（键 `<claim_id>:<seq>` 或 `delivery:<work_id>:<state>`）。
- `LocalDiagnostic`：按 `"delivery:<sha256(outbox_id)>"` 记录出站重试退避与隔离状态元数据。

### 磁盘文件与内存态实体

- **Server 聊天附件文件（`--message-attachments` 目录）**：由 `internal/server/dal/message_attachments.go` 管理的 `attachment-*` 只读（`0400`）普通文件，对应 `collab_message_attachment.storage_key`。当前仅持久化 PNG、JPEG、GIF、WebP 会话图片。
- **Server F1 制品文件（`--artifacts` 目录）**：由 `internal/server/dal/mock/artifacts.go` 管理的 `blob-*` 只读（`0400`）普通文件，对应 `artifact.storage_key`。
- **Server 内存态 Daemon 连接表（`collabHub`）**：按 `daemon_id` 保存当前 WebSocket 句柄。进程重启后从空表开始。
- **Server 内存态观察快照（`observerState`）**：观察页登录会话、`t_<sha256>` 任务快照与 HMAC 续页句柄仅保存在 Server 进程内存中，不落盘。
- **本机 `$CONNIE_HOME` 私有文件**：
  - `config/identity.json`：本机受管 `user`、`control` 密钥与 `daemon_id`。
  - `config/server.json`：受管 Server 启动配置（含引导凭据 SHA-256 摘要）。
  - `run/instance.json` 与 `run/lifecycle.lock`、`run/go-daemon.lock`：受管子进程 PID、内核进程身份、启动代次、Server HMAC 密钥及跨进程文件锁。
  - `user.json`：`connie login` 保存的用户端连接地址与 Bearer 凭据。
  - `sessions/<daemon_id>/<session_id>/binding.json`（及同目录 `lock`）：CLI 维护的受控或自主会话绑定、仅拉取型会话的首次引导标记（`guidance_pending`）、待确认认领（`pending_claim`、`claim_request`）与待重放报告（`pending_report`）。
  - `logs/server.log[.1]`、`logs/daemon.log[.1]`：受管 JSON 轮转日志。IM 适配器使用 Server 日志。
  - `skills/collab/SKILL.md`：同步至本机目录的协作技能模板。
  - `config/feishu-bots.json`：飞书适配器所属的私有机器人注册表。
  - `data/feishu-im.db`：飞书适配器的 SQLite WAL，`run/feishu-im.lock` 保证数据库同一时间由一个 Server 管理。`feishu_message` 保存事件去重键、冻结的提交请求、两端消息 ID、回复发送进度及表情状态。`feishu_cursor` 按绑定保存 Space 事件游标，和待发送回复在同一事务推进。

## 实体关系图

### Server 存储实体关系图

下图中实线表示 SQLite 外键约束，虚线表示通过 JSON 字段（`json_extract`）或磁盘存储键维护的业务关联。

```mermaid
erDiagram
  COLLAB_SPACE ||..o{ COLLAB_WORKER : "data.space_id"
  COLLAB_SPACE ||..o{ COLLAB_TASK : "data.space_id"
  COLLAB_SPACE ||..o{ COLLAB_CLAIM : "data.space_id"
  COLLAB_SPACE ||..o{ COLLAB_SPAWN : "data.space_id"
  COLLAB_SPACE ||..o{ COLLAB_EVENT : "space_id"
  COLLAB_EVENT ||..o{ COLLAB_MESSAGE_ATTACHMENT : "消息事件的 space_id 与 data.message_id"
  COLLAB_MESSAGE_ATTACHMENT ||..|| MESSAGE_ATTACHMENT_FILE : "storage_key"
  COLLAB_SPACE ||..o{ COLLAB_TOKEN : "data.space_id"
  COLLAB_WORKER ||..o{ COLLAB_TASK : "data.worker_id"
  COLLAB_WORKER |o..o{ COLLAB_EVENT : "收件人 ID 与成员代次"
  COLLAB_TASK ||..o| COLLAB_CLAIM : "data.claim_id"
  COLLAB_TASK ||..o{ COLLAB_ARTIFACT : "task_id"
  COLLAB_SPAWN ||..o| COLLAB_CLAIM : "data.work_id = id"
  COLLAB_SPAWN ||..o| COLLAB_WORKER : "data.worker_id"
  COLLAB_DAEMON ||..o{ COLLAB_SPACE : "id = data.daemon_id"
  COLLAB_DAEMON ||..o{ COLLAB_RETAINED_REGISTRATION : "id = daemon_id"

  AGENT ||--o{ TASK : "(executor_id, id)"
  TASK ||--o{ ARTIFACT : "task_id"
  ARTIFACT ||..o| ARTIFACT_BLOB_FILE : "storage_key"

  COLLAB_SPACE {
    TEXT id PK
    TEXT data "JSON: space_id, name, owner_id, daemon_id, scope, state, initiator, summary"
  }
  COLLAB_WORKER {
    TEXT id PK
    TEXT data "JSON: worker_id, space_id, daemon_id, tool, session_id, cwd, state, attach_mode, membership_epoch"
  }
  COLLAB_TASK {
    TEXT id PK
    TEXT data "JSON: task_id, space_id, worker_id, instruction, scope, state, claim_id, session_id, turn_id"
  }
  COLLAB_CLAIM {
    TEXT id PK
    TEXT data "JSON: claim_id, work_id, kind, space_id, daemon_id, state, controller_grant, router_epoch"
  }
  COLLAB_SPAWN {
    TEXT id PK
    TEXT data "JSON: spawn_id, space_id, daemon_id, role, cwd, tool, state, expires_at, binding_hash, launch_state"
  }
  COLLAB_EVENT {
    INTEGER cursor PK
    TEXT space_id
    TEXT stream "UNIQUE(stream, seq)"
    INTEGER seq "UNIQUE(stream, seq)"
    TEXT kind
    TEXT data "JSON: work_id, inbox_worker_id, membership_epoch"
  }
  COLLAB_MESSAGE_ATTACHMENT {
    TEXT space_id PK
    TEXT message_id PK
    TEXT id PK
    TEXT metadata "JSON: image_id, media_type, size, hash"
    TEXT storage_key "relative filename"
  }
  MESSAGE_ATTACHMENT_FILE {
    STRING filename PK "message-attachments/attachment-* (0400)"
  }
  COLLAB_ARTIFACT {
    TEXT task_id PK
    TEXT id PK
    TEXT metadata "JSON: artifact_id, hash, size, type, task_id"
    BLOB bytes "raw artifact bytes (<= 32 MiB)"
  }
  COLLAB_TOKEN {
    TEXT id PK "SHA-256 of issued bearer"
    TEXT data "JSON: role, daemon_id, owner_id, space_id, scope, expires_at, server_epoch, commands"
  }
  COLLAB_REQUEST {
    TEXT subject PK
    TEXT operation PK
    TEXT request_id PK
    TEXT hash
    INTEGER status
    TEXT response
  }
  COLLAB_DAEMON {
    TEXT id PK
    TEXT data "JSON capabilities"
  }
  COLLAB_RETAINED_REGISTRATION {
    TEXT daemon_id PK
    TEXT session_id PK
    TEXT registration_hash PK
  }
  AGENT {
    BLOB executor_id PK
    BLOB id PK
  }
  TASK {
    BLOB id PK
    BLOB source_ref UK
    BLOB executor_id FK
    BLOB agent_id FK
    BLOB state "JSON task struct"
    TEXT source_kind "unknown | fixture | production"
  }
  ARTIFACT {
    BLOB task_id PK,FK
    BLOB id PK
    TEXT hash
    INTEGER size
    TEXT media
    BLOB local_ref
    TEXT storage_key
  }
  ARTIFACT_BLOB_FILE {
    STRING filename PK "artifacts/blob-* (0400)"
  }
  FEISHU_NONCE {
    TEXT app_id PK
    TEXT nonce PK
    INTEGER expires_at
  }
```

### Daemon SQLite、本机私有文件与跨端标识关系图

```mermaid
erDiagram
  COLLAB_INBOX ||..o| COLLAB_QUEUE : "work_id / task_id"
  COLLAB_INBOX ||..o| COLLAB_ROUTER : "work_id / space_id"
  COLLAB_INBOX ||..o| COLLAB_LAUNCH : "work_id / spawn_id"
  COLLAB_QUEUE ||..o{ COLLAB_OUTBOX : "claim_id"
  COLLAB_ROUTER ||..o{ COLLAB_OUTBOX : "claim_id"
  COLLAB_LAUNCH ||..o{ COLLAB_OUTBOX : "claim_id"
  COLLAB_INBOX ||..o{ COLLAB_OUTBOX : "work_id (delivery receipt)"
  COLLAB_OUTBOX ||..o| LOCAL_EVENT : "id (ACKed watermark)"
  COLLAB_OUTBOX ||..o| LOCAL_DIAGNOSTIC : "delivery:sha256(id)"
  COLLAB_QUEUE ||..o{ COLLAB_HOST : "native:claim_id / completion:claim_id"
  COLLAB_LAUNCH ||..o| COLLAB_WORKER_LOCAL : "worker_id"
  COLLAB_WORKER_LOCAL ||..o{ COLLAB_QUEUE : "worker_id / session_id"
  LOCAL_CLAIM_RECOVERY ||..o| COLLAB_QUEUE : "claim_id"
  LOCAL_CLAIM_RECOVERY ||..o| COLLAB_ROUTER : "claim_id"
  LOCAL_CLAIM_RECOVERY ||..o| COLLAB_LAUNCH : "claim_id"
  LOCAL_SESSION ||..o| SESSION_BINDING_FILE : "cooperative:session_id"

  COLLAB_INBOX {
    TEXT id PK "work_id"
    TEXT record "STRICT JSON"
  }
  COLLAB_OUTBOX {
    TEXT id PK "claim:seq | delivery:work:state | cursor"
    TEXT record "STRICT JSON"
  }
  COLLAB_ROUTER {
    TEXT id PK "space_id"
    TEXT record "STRICT JSON"
  }
  COLLAB_WORKER_LOCAL {
    TEXT id PK "CollabWorker: worker_id"
    TEXT record "STRICT JSON"
  }
  COLLAB_QUEUE {
    TEXT id PK "task_id"
    TEXT record "STRICT JSON"
  }
  COLLAB_LAUNCH {
    TEXT id PK "spawn_id"
    TEXT record "STRICT JSON"
  }
  COLLAB_HOST {
    TEXT id PK "native:<claim> | completion:<claim>"
    TEXT record "STRICT JSON"
  }
  LOCAL_SESSION {
    TEXT id PK "<session_id> | cooperative:<session_id>"
    TEXT record "STRICT JSON"
  }
  LOCAL_CLAIM_RECOVERY {
    TEXT id PK "claim_id"
    TEXT record "STRICT JSON"
  }
  LOCAL_EVENT {
    TEXT id PK "outbox record id"
    TEXT record "STRICT JSON"
  }
  LOCAL_DIAGNOSTIC {
    TEXT id PK "delivery:<sha256>"
    TEXT record "STRICT JSON"
  }
  SESSION_BINDING_FILE {
    STRING path PK "sessions/<daemon_id>/<session_id>/binding.json"
  }
```

## 存储选型

1. **纯 Go 嵌入式 SQLite（`modernc.org/sqlite` v1.63.0）**：
   - 采用零 CGO 纯 Go SQLite 驱动（`internal/server/dal/sqlite.go`），保证单二进制跨 Linux / macOS 的 `amd64` 与 `arm64` 离线静态交叉编译，无需宿主安装系统 SQLite 动态库。
   - Server 与 Daemon 各自独占单连接池（`db.SetMaxOpenConns(1)`），均配置 `_txlock=immediate`、`busy_timeout(5000)` 与 `synchronous(FULL)`，在进程内串行化写事务，避免多连接锁升级死锁：
     - **Server SQLite**（`internal/server/dal/sqlite.go`）：显式开启 `foreign_keys(1)`，未显式设置 `journal_mode=WAL`；观察页查询使用 `sql.TxOptions{ReadOnly: true}` 只读事务。
     - **Daemon SQLite**（`internal/local/localstore/store.go`）：初始化强制校验 `PRAGMA journal_mode=WAL` 与 `PRAGMA user_version=1`（版本超出 `0..1` 直接拒绝打开），所有表启用 SQLite `STRICT` 类型检查。
2. **关系主键 + JSON 文档 + `json_extract` 表达式索引**：
   - 频繁演进的状态机属性、权限范围与执行证据以规范化 JSON 存入 `data`/`state`/`record` 列，同时对核心不变式（如同一活跃会话唯一挂载、同一 `work_id` 唯一认领、待消费 `spawn` 扫描、自主成员收件箱游标检索、Outbox 队头分组）建立 SQLite `json_extract` 部分索引或复合索引，兼顾无破坏性 Schema 演进与事务内强约束。
3. **双轨制品存储（SQLite `BLOB` vs 受限目录 `os.OpenRoot`）**：
   - **Collab v1 制品**直接保存在 `collab_artifact.bytes BLOB` 列内（单制品上限 `32 MiB`，单任务上限 `64 MiB` 且最多 `256` 个），元数据与字节在同一 SQLite 库内保持事务一致性。
   - **F1 任务制品**采用「SQLite 清单 + 独立制品目录只读文件」两阶段提交：字节先写入 `--artifacts` 目录下的 `blob-*` 临时文件，完成长度与 SHA-256 校验、`chmod 0400`、文件与目录 `fsync` 后，再在事务内更新 `artifact.storage_key`；读取时通过 Go `os.OpenRoot` 封闭目录边界并重验文件长度与 SHA-256，防止符号链接穿越或底层文件静默损坏。
   - **聊天附件**先将会话原图写入独立的 `--message-attachments/attachment-*`，校验长度和 SHA-256，设为 `0400` 并同步文件与目录。随后在消息事务中插入图片元数据和相对文件名。读取经 `os.OpenRoot` 重验文件。明确失败时清理本次暂存文件。提交结果含糊或进程崩溃可能留下未引用文件。
4. **私有文件系统原子持久化（`privatefs`）与内存隔离**：
   - 本机配置、实例清单、CLI 会话绑定均通过 `privatefs` 强制 `0700` 无符号链接目录、`0600` 单硬链接普通文件、临时文件 `fsync` + `rename` + 父目录 `fsync` 原子落盘，并用 `flock` 保护并发访问。
   - 观察页登录态与分页快照、Daemon 缓存的短时角色凭据及宿主原生输入输出流仅保留在进程内存中，进程重启即自动失效重验。

## 存储字段设计

以下按实体列出当前代码中实际落地的表列、存储类型、索引约束，以及 JSON 复合列与私有文件的数据结构（未包含任何代码未定义的表、列或索引）。

### Server SQLite 实体（`server.db`）

连接参数：`file:<abs_db_path>?_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)&_pragma=synchronous(FULL)&_txlock=immediate`。启动恢复更新规则见 [server.md](server.md#重启降级与状态对账)。

#### 1. 协作域实体（Collab v1，`internal/server/dal/collab_store.go`）

##### `collab_space`（协同空间）

| 字段 | 存储类型与约束 | 说明 |
| --- | --- | --- |
| `id` | `TEXT PRIMARY KEY NOT NULL` | 空间主键（等于 `data.space_id`） |
| `data` | `TEXT NOT NULL` | 空间 JSON 对象 |

- **索引**：`PRIMARY KEY(id)`。
- **`data` JSON 结构**：

```json
{
  "space_id": "string",
  "name": "string",
  "session_name": "string (optional Router member name)",
  "display_name": "string (optional Router member name)",
  "scope": { "directories": ["/abs/path"], "actions": ["edit"] },
  "owner_id": "string",
  "daemon_id": "string",
  "state": "awaiting_attach | ready | running | waiting_user | unknown | finished",
  "initiator": "string",
  "summary": "string (optional)",
  "auto_approve_spawn": false
}
```

`auto_approve_spawn` 为可选布尔字段，旧空间缺省为关闭。空间与启动记录中的内部字段 `spawn_verified` 标记已验证的自动批准偏好及启动票据。

##### `collab_worker`（空间成员）

| 字段 | 存储类型与约束 | 说明 |
| --- | --- | --- |
| `id` | `TEXT PRIMARY KEY NOT NULL` | 成员主键 `worker_id`（`[daemon_id, owner_id, session_id, space_id]` 的 SHA-256） |
| `data` | `TEXT NOT NULL` | 成员状态、能力与绑定 JSON 对象 |

- **索引**：
  - `PRIMARY KEY(id)`
  - `collab_worker_session`（唯一部分表达式索引）：`UNIQUE (json_extract(data, '$.daemon_id'), json_extract(data, '$.tool'), json_extract(data, '$.session_id')) WHERE json_extract(data, '$.state') != 'detached'`
- **`data` JSON 结构**：

```json
{
  "worker_id": "string",
  "space_id": "string",
  "daemon_id": "string",
  "tool": "codex",
  "session_id": "string",
  "cwd": "/abs/path",
  "state": "attached | detaching | detached",
  "attach_mode": "controlled | cooperative",
  "identity_source": "host_verified | local_registration",
  "membership_epoch": 1,
  "capabilities": {
    "bind_existing": true,
    "input_busy": true,
    "exclusive_turn": true,
    "steer_supported": true,
    "self_pull": false,
    "self_report": true
  },
  "session_name": "string (optional)",
  "display_name": "string (optional in controlled, required in cooperative)",
  "registration_hash": "64-hex sha256 (optional, cooperative)",
  "registration_grant": "64-hex sha256 (optional, cooperative)",
  "registration_name_hash": "64-hex sha256 (optional, after owner rename)",
  "removed_at": 1700000000000,
  "last_seen_at": 1700000000000
}
```

`registration_name_hash` 在所有者首次改名后保留自主成员原登记名称的校验摘要。`removed_at` 仅用于所有者移除成员，记录移除时间并从成员列表隐藏该绑定。

##### `collab_task`（协同任务）

| 字段 | 存储类型与约束 | 说明 |
| --- | --- | --- |
| `id` | `TEXT PRIMARY KEY NOT NULL` | 任务主键 `task_id` |
| `data` | `TEXT NOT NULL` | 任务指令、范围与结算状态 JSON 对象 |

- **索引**：
  - `PRIMARY KEY(id)`
  - `collab_worker_tasks`（表达式索引）：`(json_extract(data, '$.space_id'), json_extract(data, '$.worker_id'), json_extract(data, '$.state'))`
- **`data` JSON 结构**：

```json
{
  "task_id": "string",
  "space_id": "string",
  "worker_id": "string",
  "instruction": "string",
  "scope": { "directories": ["/abs/path"], "actions": ["edit"] },
  "state": "accepted | running | unknown | succeeded | failed | cancelled",
  "claim_id": "string",
  "queued": true,
  "cancel_requested": false,
  "title": "string (optional)",
  "session_id": "string (optional)",
  "turn_id": "string (optional, controlled)",
  "host_mode": "real | mock | unknown (optional, controlled)",
  "membership_epoch": 1,
  "execution_mode": "cooperative (optional)",
  "execution_checked_until": 1700000060000,
  "revoked_before_start": true,
  "result_received": true,
  "execution_stopped": true,
  "result_conflict": true,
  "completion_basis": "self_report (optional, cooperative)",
  "self_reported_finished": true
}
```

##### `collab_claim`（工作认领）

| 字段 | 存储类型与约束 | 说明 |
| --- | --- | --- |
| `id` | `TEXT PRIMARY KEY NOT NULL` | 认领主键 `claim_id`（受控模式等于 `work_id`，自主模式单独生成） |
| `data` | `TEXT NOT NULL` | 认领上下文与代次 JSON 对象 |

- **索引**：
  - `PRIMARY KEY(id)`
  - `collab_claim_work`（唯一表达式索引）：`UNIQUE (json_extract(data, '$.work_id'))`（自主认领无 `work_id`，提取值为 `NULL`）
- **`data` JSON 结构**：

```json
{
  "claim_id": "string",
  "work_id": "string (optional, controlled)",
  "kind": "wake | task | spawn",
  "space_id": "string",
  "daemon_id": "string",
  "state": "claimed | started | unknown | completed | failed",
  "scope": { "directories": ["/abs/path"], "actions": ["edit"] },
  "controller": "string (optional, controlled)",
  "controller_grant": "64-hex sha256 (optional, controlled)",
  "owner_id": "string (optional, controlled)",
  "host_mode": "real | mock | unknown (optional, controlled)",
  "work": { "...": "notice snapshot (optional, controlled)" },
  "session_id": "string (optional)",
  "router_epoch": 1,
  "rewake_required": true,
  "task_id": "string (optional, task)",
  "spawn_id": "string (optional, spawn)",
  "launch_id": "string (optional, spawn)",
  "daemon_instance_id": "string (optional, spawn)",
  "execution_mode": "cooperative (optional)",
  "worker_id": "string (optional, cooperative)",
  "membership_epoch": 1
}
```

##### `collab_spawn`（受控 Worker 审批与启动）

| 字段 | 存储类型与约束 | 说明 |
| --- | --- | --- |
| `id` | `TEXT PRIMARY KEY NOT NULL` | 审批记录主键 `spawn_id` |
| `data` | `TEXT NOT NULL` | 审批参数、绑定哈希与启动状态 JSON 对象 |

- **索引**：
  - `PRIMARY KEY(id)`
  - `collab_spawn_ready`（部分表达式索引）：`(json_extract(data, '$.expires_at')) WHERE json_extract(data, '$.state') = 'approved' AND json_extract(data, '$.launch_state') = 'not_started'`
- **`data` JSON 结构**：

```json
{
  "spawn_id": "string",
  "space_id": "string",
  "daemon_id": "string",
  "role": "string",
  "cwd": "/abs/path",
  "tool": "codex",
  "reason": "string",
  "state": "pending | approved | rejected | expired",
  "expires_at": 1700001800000,
  "binding_hash": "64-hex sha256",
  "launch_state": "not_started | claimed | started | unknown | failed",
  "work_id": "string (optional)",
  "launch_id": "string (optional)",
  "daemon_instance_id": "string (optional)",
  "session_id": "string (optional)",
  "worker_id": "string (optional)"
}
```

空间自动批准的申请直接存为 `approved`，与手动批准使用相同的字段和启动索引。批准来源记在申请和工作通知事件的 `data.auto_approved` 中。

##### `collab_event`（空间与流事件日志）

| 字段 | 存储类型与约束 | 说明 |
| --- | --- | --- |
| `cursor` | `INTEGER PRIMARY KEY` | 全局单调递增事件游标 |
| `space_id` | `TEXT NOT NULL` | 所属空间 ID |
| `stream` | `TEXT NOT NULL` | 事件流键（如 `notice:<work_id>`、`task:<id>`、`claim:<id>` 等） |
| `seq` | `INTEGER NOT NULL` | 同一 `stream` 内从 `1` 连续递增序号 |
| `kind` | `TEXT NOT NULL` | 事件类型标识 |
| `data` | `TEXT NOT NULL` | 按流类型组织的 JSON 载荷 |

- **索引与唯一约束**：
  - `PRIMARY KEY(cursor)`
  - `UNIQUE(stream, seq)`
  - `collab_worker_inbox` 是 `collab_event` 上的索引，按空间、`inbox_worker_id`、`membership_epoch` 和游标定位 Worker 的收件项。图中 `COLLAB_WORKER` 与 `COLLAB_EVENT` 的连线表示这层关联。
  - `collab_router_inbox_v3` 也是 `collab_event` 上的索引，按空间和游标定位 Router 的收件项。图中 `COLLAB_SPACE` 与 `COLLAB_EVENT` 的连线表示事件所属空间。
- **`data` JSON 结构（按 `stream` 区分）**：
  - `notice:<work_id>`：`{"work_id", "space_id", "daemon_id", "kind", "created_at", ...}`。定向给 Worker 的条目包含 `inbox_worker_id` 和 `membership_epoch`。受管会话的提醒回执依 `delivery_id` 关联。
  - `task:<task_id>`：`{"kind": "progress | blocked | result", "summary": "...", "artifact_ids": ["..."], "evidence": {...}}`。
  - `claim:<claim_id>`：`{"kind": "started | bound | stopped | unknown | failed | resumed | cancel_ack | reconcile", "evidence": {...}}`。
  - `message:<id>`：`{"space_id", "kind": "message", "message_id", "text", "created_at", "work_id", "delivery_id", "daemon_id", "target_role": "router", "delivery_state", "images"?}`。`images` 按提交顺序记录 `image_id`、`media_type`、`size` 和 SHA-256 `hash`，只发图时 `text` 为空字符串。
  - `reply:<item_id>` / `router-reply:<item_id>`：`{"space_id", "kind", "text", "created_at", "message_id" | "item_id", "reply_id", ...}`（需投递时含 `work_id`、`delivery_id`、`target_role`、`delivery_state` 或自主收件箱路由字段）。
  - `delivery:<work_id>`：`{"work_id", "delivery_id", "space_id", "delivery_state", "created_at", "delivery_reason"?, "receipt_id"?, "session_id"?, "turn_id"?}`。
  - Router 与 Worker 的会话消息分别写入独立的 `notice:<work_id>` 流，含 `kind=message`、`sender_role`、`worker_id`、成员代次和投递字段。Router 信件含认证主体 `from`，Worker 来信含 `target_role=router`。可选 `item_id` 保存上文 `work_id`，允许多条新信引用同一上文。PMO 用户消息使用独立的 `message:<id>` 流。
  - `cooperative-reply:<item_id>`：存量提问答复的一次绑定，数据为 `{"work_id": "..."}`；`cooperative-ack:<stream>`：`{"item_id": "..."}`。

##### `collab_message_attachment`、`collab_artifact`、`collab_token`、`collab_request`、`collab_daemon`、`collab_retained_registration`

| 实体表 | 字段与存储类型 | 索引与唯一约束 | JSON 复合字段数据结构 |
| --- | --- | --- | --- |
| `collab_message_attachment` | `space_id TEXT NOT NULL`<br>`message_id TEXT NOT NULL`<br>`id TEXT NOT NULL`<br>`metadata TEXT NOT NULL`<br>`storage_key TEXT NOT NULL` | `PRIMARY KEY(space_id, message_id, id)` | `metadata` 保存 `image_id`、`media_type`、`size`、`hash`。图片行、消息事件、投递与幂等响应同事务提交。事件、响应和工作项只携带图片元数据。 |
| `collab_artifact` | `task_id TEXT NOT NULL`<br>`id TEXT NOT NULL`<br>`metadata TEXT NOT NULL`<br>`bytes BLOB` | `PRIMARY KEY(task_id, id)` | `metadata`：`{"artifact_id": "string", "task_id": "string", "hash": "64-hex", "size": 1024, "type": "text/plain"}`（`bytes` 未上传前为 `NULL`） |
| `collab_token` | `id TEXT PRIMARY KEY NOT NULL`（Bearer 明文 SHA-256）<br>`data TEXT NOT NULL` | `PRIMARY KEY(id)` | `data`：`{"role": "router\|worker", "subject", "daemon_id", "owner_id", "space_id", "grant_id", "controller", "expires_at", "scope", "commands": [...], "server_epoch"?, "create_request"?, "attach_mode"?, "membership_epoch"?, "session_id"?, "session_name"?, "cwd"?, "attach_proof_hash"?, "task_id"?, "claim_id"?, "router_epoch"?}` |
| `collab_request` | `subject TEXT NOT NULL`<br>`operation TEXT NOT NULL`<br>`request_id TEXT NOT NULL`<br>`hash TEXT NOT NULL`<br>`status INTEGER NOT NULL`<br>`response TEXT NOT NULL` | `PRIMARY KEY(subject, operation, request_id)` | `operation`：`["<route_path>", {"<param>": "<val>"}]`；`response`：接口原始响应 JSON（`tokens` 路由仅存 `{"nonce", "expires_at", "server_epoch"?}`） |
| `collab_daemon` | `id TEXT PRIMARY KEY NOT NULL`<br>`data TEXT NOT NULL` | `PRIMARY KEY(id)` | `data`：`{"tools": ["codex"], "host_mode": "real\|mock", "ws_wakeup": false, "http_fallback": true, "resume": bool, "orphan_reconcile": bool, "visible_spawn": bool, "background_spawn": bool, "bind_existing": bool, "input_busy": bool, "exclusive_turn": bool, "steer_supported": bool}` |
| `collab_retained_registration` | `daemon_id TEXT NOT NULL`<br>`session_id TEXT NOT NULL`<br>`registration_hash TEXT NOT NULL` | `PRIMARY KEY(daemon_id, session_id, registration_hash)` | 无 JSON 字段（纯标量防重用表） |

#### 2. F1 任务信封、观察页分区与飞书防重放实体（`internal/server/dal/mock/schema.go`、`internal/server/dal/observer.go`）

| 实体表 | 字段与存储类型 | 索引与约束 |
| --- | --- | --- |
| `agent` | `executor_id BLOB NOT NULL`<br>`id BLOB NOT NULL` | `PRIMARY KEY(executor_id, id)` |
| `task` | `id BLOB PRIMARY KEY NOT NULL`<br>`source_ref BLOB NOT NULL UNIQUE`<br>`executor_id BLOB NOT NULL`<br>`agent_id BLOB NOT NULL`<br>`state BLOB NOT NULL`（JSON 字节）<br>`source_kind TEXT NOT NULL DEFAULT 'unknown'` | `PRIMARY KEY(id)`<br>`UNIQUE(source_ref)`<br>`FOREIGN KEY(executor_id, agent_id) REFERENCES agent(executor_id, id)`<br>`CHECK(source_kind IN ('unknown', 'fixture', 'production'))`<br>`task_agent(executor_id, agent_id, id)`<br>`task_source_kind_id(source_kind, id)` |
| `artifact` | `task_id BLOB NOT NULL REFERENCES task(id)`<br>`id BLOB NOT NULL`<br>`hash TEXT NOT NULL`<br>`size INTEGER NOT NULL`<br>`media TEXT NOT NULL`<br>`local_ref BLOB`<br>`storage_key TEXT` | `PRIMARY KEY(task_id, id)` |
| `feishu_nonce` | `app_id TEXT NOT NULL`<br>`nonce TEXT NOT NULL`<br>`expires_at INTEGER NOT NULL` | `PRIMARY KEY(app_id, nonce)`<br>`feishu_nonce_expiry(expires_at)` |

- **`task.state` JSON 结构（`server.task`）**：

```json
{
  "View": {
    "dispatch": { "version": 1, "type": "dispatch", "message_id": "string", "payload": {} },
    "confirmation": { "state": "none | pending | approve | deny | expired", "expires_at": 1700000600, "binding_hash": "64-hex" },
    "cancel_requested": false,
    "execution_state": "accepted | running | unknown | succeeded | failed | cancelled",
    "last_event_seq": 0,
    "result": null,
    "reply": { "state": "none | sent | unknown", "reply_ref": "string", "result_ref": null }
  },
  "Source": {
    "MessageRef": "string",
    "Initiator": "string",
    "AuthorizationRef": "string",
    "Target": [],
    "ContentHash": "64-hex",
    "ReplyRef": "string",
    "ConfirmationRequired": true,
    "AllowCancel": true,
    "ReplyOutcome": "sent | unknown"
  },
  "Eligible": true,
  "Cancel": null,
  "Thread": "string",
  "Turn": "string",
  "Evidence": "string",
  "Events": [],
  "Dedup": { "status": { "<idempotency_key>": {} } }
}
```

### Daemon SQLite 实体（`daemon.db`）

连接参数：`file:<abs_db_path>?_txlock=immediate&_pragma=busy_timeout(5000)&_pragma=synchronous(FULL)`，初始化校验 `PRAGMA journal_mode = WAL` 与 `PRAGMA user_version = 1`（`internal/local/localstore/store.go`）。

全部 11 张表采用统一的 `STRICT` 表列结构：

| 字段 | 存储类型与约束 | 说明 |
| --- | --- | --- |
| `id` | `TEXT PRIMARY KEY` | 实体记录键 |
| `record` | `TEXT NOT NULL` | 序列化后的 JSON 对象 |

- **二级与表达式索引**：
  - 所有表均具备 `PRIMARY KEY(id)`。
  - `CollabWorker` 唯一部分表达式索引 `CollabExclusiveSession`：`UNIQUE (json_extract(record, '$.session_id')) WHERE json_extract(record, '$.state') != 'detached'`。
  - `CollabOutbox` 表达式索引 `LocalOutboxDeliveryKey`：`(COALESCE(json_extract(record, '$.claim_id'), json_extract(record, '$.work_id')))`。

各实体 `id` 键规则与 `record` JSON 数据结构：

1. **`CollabInbox`**（`id = "<work_id>"`）：保存 `/work` 下发的工作项 JSON 全文；投递类条目在本机更新 `delivery_state`（`"queued" | "dispatching" | "delivered" | "unsupported" | "failed" | "unknown"`）。
2. **`CollabOutbox`**：
   - 扫描游标行（`id = "cursor"`，`localstore.Scan`）：
     ```json
     {
       "origin": "http://127.0.0.1:8787",
       "identity": ["local-...", "local-..."],
       "cursor": 42,
       "server_epoch": "string",
       "next_page_cursor": "string (optional)",
       "pending_epoch": "string (optional)"
     }
     ```
   - 出站事件/回执行（`id = "<claim_id>:<seq>"` 或 `"delivery:<work_id>:<state>"`，`daemon.outgoing`）：
     ```json
     {
       "id": "string",
       "claim_id": "string (optional)",
       "work_id": "string (optional)",
       "payload": { "seq": 1, "kind": "started", "evidence": {} },
       "state": "retry | quarantined (optional)",
       "attempts": 1,
       "next_attempt_at": 1700000001000
     }
     ```
3. **`CollabRouter`**（`id = "<space_id>"`）、**`CollabQueue`**（`id = "<task_id>"`）、**`CollabLaunch`**（`id = "<spawn_id>"`）（共用 `daemon.row`）：
   ```json
   {
     "id": "string",
     "space_id": "string",
     "state": "queued | claiming | consuming | starting | running | stopped | completed | failed | cancelled | unknown",
     "seq": 1,
     "claim_id": "string",
     "session_id": "string",
     "task_id": "string (optional, CollabQueue)",
     "work_id": "string (optional)",
     "launch_id": "string (optional, CollabLaunch)",
     "cwd": "/abs/path (optional)",
     "scope": { "directories": ["/abs/path"], "actions": ["edit"] },
     "worker_id": "string (optional)",
     "kind": "task | cancel (optional, CollabQueue)",
     "turn_id": "string (optional, CollabQueue)",
     "cancel_requested": false,
     "interrupt_sent": false,
     "controller_grant": "64-hex sha256 (optional, CollabRouter)",
     "credential_pending": false
   }
   ```
4. **`CollabWorker`**（`id = "<worker_id>"`）：
   ```json
   {
     "worker_id": "string",
     "space_id": "string",
     "session_id": "string",
     "daemon_id": "string",
     "cwd": "/abs/path",
     "state": "attached | detaching | detached",
     "scope": { "directories": ["/abs/path"], "actions": ["edit"] }
   }
   ```
5. **`CollabHost`**（原生证据与结算确认）：
   - `id = "native:<claim_id>"`（兼容只读旧键 `"task:<claim_id>"`，`host.Evidence`）：`{"summary"?, "space_id"?, "scope"?, "claim_id", "session_id", "task_id"?, "work_id"?, "launch_id"?, "cwd"?, "thread_id"?, "turn_id"?, "source", "state": "succeeded|failed|cancelled", "verified": true, "owned": true, "visible"?, "intervenable"?}`。
   - `id = "completion:<claim_id>"`（`localstore.Completion`）：`{"result": {...}, "stopped": {...}, "without_result": false, "release_pending": false, "released": true}`。
6. **`LocalSession`**：
   - 受控开放会话（`id = "<session_id>"`）：`{"state": "open", "host_mode": "real|mock", "session_id", "launch_id", "visible": false, "intervenable": false, "cwd"}`。
   - 自主成员登记（`id = "cooperative:<session_id>"`）：`{"worker_id", "space_id", "session_id", "daemon_id", "cwd", "state": "attached", "scope"?, "membership_epoch": 1, "attach_mode": "cooperative", "registration_hash": "64-hex"}`。
   - 自主成员的 Codex 投递游标（`id = "cooperative-delivery:<worker_id>:<membership_epoch>"`）保存为最后处理的收件条目游标整数。同一事务保存布尔标记 `cooperative-guidance:v1:<worker_id>:<membership_epoch>`，记录首次协作指令是否已随提醒发起投递。
7. **`LocalClaimRecovery`**（`id = "<claim_id>"`）：保存 `/work` 响应 `claims` 数组中单条在途受控认领投影 JSON。
8. **`LocalEvent`**（`id = "<outbox_id>"`）：`{"claim_id": "string", "work_id": "string", "last_seq": 1}`。
9. **`LocalDiagnostic`**（`id = "delivery:<sha256(outbox_id)>"`）：`{"stage": "retry | quarantined", "attempts": 1, "next_attempt_at": 1700000001000}`。

### 本机私有文件与磁盘制品实体

本机私有文件统一通过 `privatefs` 以 `0600` 单硬链接普通文件存储（无索引，按固定相对路径寻址）：

| 路径 | 存储类型与权限 | JSON 数据结构或内容说明 |
| --- | --- | --- |
| `$CONNIE_HOME/config/codex.json` | JSON（`0600`） | 本机 Router 和 Worker 的继承选项与历史接入范围。 |
| `$CONNIE_HOME/{router,worker}-home/.connie-profile.json` | JSON（`0600`） | Connie 创建的链接目标与生成配置的摘要，用于识别可清理的项。 |
| `$CONNIE_HOME/config/google.json` | JSON（`0600`） | Google Web 客户端 ID 和本机唯一授权账号的 subject 或 Gmail 地址。 |
| `$CONNIE_HOME/config/workbench-sessions.json` | JSON（`0600`） | Daemon 原子保存登录配置摘要及会话 SHA-256 摘要对应的到期时间。 |
| `$CONNIE_HOME/config/approval-passkey.json` | JSON（`0600`） | 用户句柄和 WebAuthn 凭据公钥记录，独占创建，私钥由认证器管理。 |
| `$CONNIE_HOME/config/identity.json` | JSON（`0600`） | `{"schema_version": 1, "user": "64-hex", "control": "64-hex", "daemon_id": "local-<24hex>"}` |
| `$CONNIE_HOME/config/server.json` | JSON（`0600`） | `{"mock": bool, "fixture_bearer": "string", "executors": [{"executor_id", "bearer", "agent_ids": [...]}], "mock_sources": [...], "artifact_media_types": [...], "collab_credentials": [{"bearer_hash", "bearer_segments"?, "role": "user\|daemon", "subject", "daemon_id"?, "owner_id"?, "scope"?, "expires_at"?}], "confirmation_ttl_seconds"?, "input_seeds"?}` |
| `$CONNIE_HOME/run/instance.json` | JSON（`0600`） | `{"schema_version": 1, "runtime": "go", "port": 8787, "host_mode": "real\|mock", "backend": "app-server\|exec", "server": {"process_identity", "config_hash", "pid", "generation", "key"}?, "daemon": {"process_identity", "pid", "generation"}?}` |
| `$CONNIE_HOME/user.json` | JSON（`0600`） | `{"server": "http://...", "token": "string"}` |
| `$CONNIE_HOME/sessions/<daemon_id>/<session_id>/binding.json` | JSON（`0600`） | `{"guidance_pending"?, "membership_epoch"?, "session_id", "space_id"?, "worker_id"?, "server", "registration", "cwd", "display_name"?, "attach_mode": "controlled\|cooperative", "state", "request_id", "task_id"?, "claim_id"?, "seq": 0, "pending_report"?, "pending_claim"?, "claim_request"?}` |
| `--artifacts/blob-*` | 二进制文件（`0400`） | F1 已发布制品字节（由 `artifact.storage_key` 引用，读取经 `os.OpenRoot` 重验长度与 SHA-256） |
| `--message-attachments/attachment-*` | 二进制文件（`0400`） | 会话配图原始字节，由 `collab_message_attachment.storage_key` 引用。受管目录为 `$CONNIE_HOME/data/message-attachments/`。 |
| `$CONNIE_HOME/logs/{server,daemon}.log[.1]` | 行分隔 JSON（`0600`） | 本机结构化日志（单文件 `1 MiB` 轮转，保留 `.1` 一代历史） |
| `$CONNIE_HOME/run/{lifecycle,go-daemon}.lock`、`sessions/.../lock` | 锁文件（`0600`） | `flock` 独占互斥锁文件 |
| `$CONNIE_HOME/skills/collab/SKILL.md` | Markdown（`0600`） | 同步至本机的外部 Agent 协作技能说明 |
| `$CONNIE_HOME/router-home/skills/collab/SKILL.md` | Markdown（`0600`） | 同步至隔离 Codex Home 的 Router 协作技能说明 |
