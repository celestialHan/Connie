# 存储设计

本文按当前代码实现说明 Connie 在协调服务端（Server）与本机执行及控制端（Daemon / CLI）的数据实体定义、实体关系图、存储选型及精确 SQL 表结构设计。架构全貌见 [architecture.md](architecture.md)，两端状态推进与事务逻辑分别见 [server.md](server.md) 与 [daemon.md](daemon.md)。

## 实体定义

Server 与本机端各自维护独立的 SQLite 数据库与受限目录，两端之间不共享数据库文件或磁盘路径，仅通过 `space_id`、`worker_id`、`task_id`、`claim_id`、`spawn_id`、`work_id` 与 `session_id` 等业务标识符对账。

### Server SQLite 实体（`server.db`）

服务端在单个 SQLite 库中同时维护两组互不交叉的表集合：

1. **协作域实体（Collab v1，`server/collab_store.go`）**：
   - `collab_space`：协同空间记录，承载目标 `goal`、所属 `owner_id`、绑定 `daemon_id`、目录与动作授权 `scope`、发起者 `initiator`、当前空间 `state` 及结案 `summary`。
   - `collab_worker`：空间成员记录，区分受控模式（`controlled`，`identity_source="host_verified"`）与自主模式（`cooperative`，`identity_source="local_registration"`），维护 `session_id`、`cwd`、`state`（`attached` | `detaching` | `detached`）、`membership_epoch`、`capabilities`、展示名及自主登记摘要。
   - `collab_task`：协同任务记录，关联 `space_id` 与 `worker_id`，记录指令、`scope`、任务 `state`、当前 `claim_id`、排队与取消锁存标记、原生 `session_id`/`turn_id`、结果与停止证据到达标记（`result_received`、`execution_stopped`、`result_conflict`）及自主完成依据（`completion_basis`、`self_reported_finished`）。
   - `collab_claim`：Daemon 或自主成员对工作项的认领记录（`wake`、`task`、`spawn`），维护 `claim_id`、`work_id`、认领 `state`、控制端身份摘要 `controller_grant`、`router_epoch` 与 `rewake_required` 标记。
   - `collab_spawn`：Router 发起的受控 Worker 新建审批记录，维护审批 `state`（`pending` | `approved` | `rejected` | `expired`）、`expires_at`、`binding_hash`、关联 `work_id`、`launch_state`（`not_started` | `claimed` | `started` | `unknown` | `failed`）、`launch_id` 与最终绑定的 `worker_id`。
   - `collab_event`：按全局自增 `cursor` 与流内连续 `(stream, seq)` 组织的追加事件表，统一承载工作通知（`notice:<work_id>`）、任务报告（`task:<task_id>`）、认领事件（`claim:<claim_id>`）、用户消息与各方回复（`message:<id>`、`reply:<id>`、`router-reply:<id>`、`cooperative-reply:<id>`）、投递回执（`delivery:<work_id>`）及自主收件确认（`cooperative-ack:<stream>`）。
   - `collab_artifact`：协同任务制品表，同时保存制品元数据 JSON 与上传后的原始字节 `bytes`（`BLOB`）。
   - `collab_token`：Daemon 签发的短时角色凭据表，以凭据明文的 SHA-256 摘要为主键，保存角色、`server_epoch`、`membership_epoch`/`router_epoch`、`expires_at`、授权 `scope` 与允许的路由命令列表。
   - `collab_request`：协作 `POST` 写请求持久幂等表，按请求主体摘要、路由操作与 `request_id` 保存请求体哈希、HTTP 状态码与原始响应 JSON（签发凭据时响应仅存 `nonce`）。
   - `collab_daemon`：Daemon 通过 `/capabilities` 申报的宿主模式、工具列表与执行能力快照。
   - `collab_retained_registration`：自主协作会话已使用过的 `(daemon_id, session_id, registration_hash)` 集合，防止旧登记密钥被同一逻辑会话重用。

2. **任务信封与外围校验实体（F1 / Observer / Feishu，`server/store.go`、`observer_read.go`、`feishu.go`）**：
   - `agent`：服务端启动配置中登记的 `(executor_id, agent_id)` 白名单表。
   - `task`：F1 任务主表，保存任务主键、全局唯一来源引用 `source_ref`、所属 `(executor_id, agent_id)`、来源分区 `source_kind`（`unknown` | `fixture` | `production`）及完整序列化的任务状态 JSON（`state`）。
   - `artifact`：F1 任务制品清单表，记录制品哈希、字节长度、媒体类型、执行端本地引用 `local_ref` 与服务端已验证磁盘文件名 `storage_key`。
   - `feishu_nonce`：飞书签名回调随机数防重放表，按 `(app_id, nonce)` 记录有效窗口截止秒级时间戳 `expires_at`。

### Daemon SQLite 实体（`daemon.db`）

本机守护进程在 `$CONNIE_HOME/data/daemon.db` 中维护 11 张统一键值结构的 `STRICT` 表（`server/internal/localstore/store.go`）：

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

- **Server F1 制品文件（`--artifacts` 目录）**：由 `server/artifacts.go` 管理的 `blob-*` 只读（`0400`）普通文件，对应 `artifact.storage_key`。
- **Server 内存态观察快照（`observerState`）**：观察页登录会话、`t_<sha256>` 任务快照与 HMAC 续页句柄仅保存在 Server 进程内存中，不落盘。
- **本机 `$CONNIE_HOME` 私有文件**：
  - `config/identity.json`：本机受管 `user`、`control` 密钥与 `daemon_id`。
  - `config/server.json`：受管 Server 启动配置（含引导凭据 SHA-256 摘要）。
  - `run/instance.json` 与 `run/lifecycle.lock`、`run/go-daemon.lock`：受管子进程 PID、内核进程身份、启动代次、Server HMAC 密钥及跨进程文件锁。
  - `user.json`：`connie login` 保存的用户端连接地址与 Bearer 凭据。
  - `sessions/<daemon_id>/<session_id>/binding.json`（及同目录 `lock`）：CLI 维护的受控或自主会话绑定、待确认认领（`pending_claim`、`claim_request`）与待重放报告（`pending_report`）。
  - `logs/server.log[.1]`、`logs/daemon.log[.1]`：受管 JSON 轮转日志。
  - `skills/collab/SKILL.md`：同步至本机目录的协作技能模板。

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
  COLLAB_SPACE ||..o{ COLLAB_TOKEN : "data.space_id"
  COLLAB_WORKER ||..o{ COLLAB_TASK : "data.worker_id"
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
    TEXT data "JSON: space_id, goal, owner_id, daemon_id, scope, state, initiator, summary"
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
    TEXT data "JSON payload"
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
   - 采用零 CGO 纯 Go SQLite 驱动（`server/sqlite.go`），保证单二进制跨 Linux / macOS 的 `amd64` 与 `arm64` 离线静态交叉编译，无需宿主安装系统 SQLite 动态库。
   - Server 与 Daemon 各自独占单连接池（`db.SetMaxOpenConns(1)`），均配置 `_txlock=immediate`、`busy_timeout(5000)` 与 `synchronous(FULL)`，在进程内串行化写事务，避免多连接锁升级死锁：
     - **Server SQLite**（`server/store.go`）：显式开启 `foreign_keys(1)`，未显式设置 `journal_mode=WAL`；观察页查询使用 `sql.TxOptions{ReadOnly: true}` 只读事务。
     - **Daemon SQLite**（`server/internal/localstore/store.go`）：初始化强制校验 `PRAGMA journal_mode=WAL` 与 `PRAGMA user_version=1`（版本超出 `0..1` 直接拒绝打开），所有表启用 SQLite `STRICT` 类型检查。
2. **关系主键 + JSON 文档 + `json_extract` 表达式索引**：
   - 频繁演进的状态机属性、权限范围与执行证据以规范化 JSON 存入 `data`/`state`/`record` 列，同时对核心不变式（如同一活跃会话唯一挂载、同一 `work_id` 唯一认领、待消费 `spawn` 扫描、自主成员收件箱游标检索、Outbox 队头分组）建立 SQLite `json_extract` 部分索引或复合索引，兼顾无破坏性 Schema 演进与事务内强约束。
3. **双轨制品存储（SQLite `BLOB` vs 受限目录 `os.OpenRoot`）**：
   - **Collab v1 制品**直接保存在 `collab_artifact.bytes BLOB` 列内（单制品上限 `32 MiB`，单任务上限 `64 MiB` 且最多 `256` 个），元数据与字节在同一 SQLite 库内保持事务一致性。
   - **F1 任务制品**采用「SQLite 清单 + 独立制品目录只读文件」两阶段提交：字节先写入 `--artifacts` 目录下的 `blob-*` 临时文件，完成长度与 SHA-256 校验、`chmod 0400`、文件与目录 `fsync` 后，再在事务内更新 `artifact.storage_key`；读取时通过 Go `os.OpenRoot` 封闭目录边界并重验文件长度与 SHA-256，防止符号链接穿越或底层文件静默损坏。
4. **私有文件系统原子持久化（`privatefs`）与内存隔离**：
   - 本机配置、实例清单、CLI 会话绑定均通过 `privatefs` 强制 `0700` 无符号链接目录、`0600` 单硬链接普通文件、临时文件 `fsync` + `rename` + 父目录 `fsync` 原子落盘，并用 `flock` 保护并发访问。
   - 观察页登录态与分页快照、Daemon 缓存的短时角色凭据及宿主原生输入输出流仅保留在进程内存中，进程重启即自动失效重验。

## 存储字段设计

以下 SQL 语句精确提取自当前代码中的建表、迁移与启动恢复实现，未添加任何代码未定义的表、列或索引。

### Server SQLite 连接参数与表结构

Server 打开数据库的 URI 查询串（`server/store.go`）：

```text
file:<abs_db_path>?_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)&_pragma=synchronous(FULL)&_txlock=immediate
```

#### 1. F1 任务信封、观察页分区与飞书防重放表（`server/store.go`、`server/observer_read.go`）

```sql
CREATE TABLE IF NOT EXISTS feishu_nonce (
    app_id TEXT NOT NULL,
    nonce TEXT NOT NULL,
    expires_at INTEGER NOT NULL,
    PRIMARY KEY(app_id, nonce)
);
CREATE INDEX IF NOT EXISTS feishu_nonce_expiry ON feishu_nonce(expires_at);

CREATE TABLE IF NOT EXISTS agent (
    executor_id BLOB NOT NULL,
    id BLOB NOT NULL,
    PRIMARY KEY (executor_id, id)
);

CREATE TABLE IF NOT EXISTS task (
    id BLOB PRIMARY KEY NOT NULL,
    source_ref BLOB NOT NULL UNIQUE,
    executor_id BLOB NOT NULL,
    agent_id BLOB NOT NULL,
    state BLOB NOT NULL,
    FOREIGN KEY (executor_id, agent_id) REFERENCES agent(executor_id, id)
);
CREATE INDEX IF NOT EXISTS task_agent ON task(executor_id, agent_id, id);

-- 幂等迁移（当 pragma_table_info('task') 不含 source_kind 列时执行）：
ALTER TABLE task ADD COLUMN source_kind TEXT NOT NULL DEFAULT 'unknown'
    CHECK (source_kind IN ('unknown', 'fixture', 'production'));
CREATE INDEX IF NOT EXISTS task_source_kind_id ON task(source_kind, id);

CREATE TABLE IF NOT EXISTS artifact (
    task_id BLOB NOT NULL REFERENCES task(id),
    id BLOB NOT NULL,
    hash TEXT NOT NULL,
    size INTEGER NOT NULL,
    media TEXT NOT NULL,
    local_ref BLOB,
    storage_key TEXT,
    PRIMARY KEY(task_id, id)
);
```

- `task.state` 序列化的 Go 结构为 `server.task`（JSON 键包含 `View`、`Source`、`Eligible`、`Cancel`、`Thread`、`Turn`、`Evidence`、`Events`、`Dedup`；其中 `View` 含 `dispatch`、`confirmation`、`cancel_requested`、`execution_state`、`last_event_seq`、`result`、`reply`）。

#### 2. Collab v1 协作表、表达式索引与启动恢复 SQL（`server/collab_store.go`）

```sql
CREATE TABLE IF NOT EXISTS collab_space(
    id TEXT PRIMARY KEY NOT NULL,
    data TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS collab_worker(
    id TEXT PRIMARY KEY NOT NULL,
    data TEXT NOT NULL
);
CREATE UNIQUE INDEX IF NOT EXISTS collab_worker_session ON collab_worker(
    json_extract(data, '$.daemon_id'),
    json_extract(data, '$.tool'),
    json_extract(data, '$.session_id')
) WHERE json_extract(data, '$.state') != 'detached';

CREATE TABLE IF NOT EXISTS collab_task(
    id TEXT PRIMARY KEY NOT NULL,
    data TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS collab_worker_tasks ON collab_task(
    json_extract(data, '$.space_id'),
    json_extract(data, '$.worker_id'),
    json_extract(data, '$.state')
);

CREATE TABLE IF NOT EXISTS collab_claim(
    id TEXT PRIMARY KEY NOT NULL,
    data TEXT NOT NULL
);
CREATE UNIQUE INDEX IF NOT EXISTS collab_claim_work ON collab_claim(
    json_extract(data, '$.work_id')
);

CREATE TABLE IF NOT EXISTS collab_spawn(
    id TEXT PRIMARY KEY NOT NULL,
    data TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS collab_spawn_ready ON collab_spawn(
    json_extract(data, '$.expires_at')
) WHERE json_extract(data, '$.state') = 'approved'
    AND json_extract(data, '$.launch_state') = 'not_started';

CREATE TABLE IF NOT EXISTS collab_token(
    id TEXT PRIMARY KEY NOT NULL,
    data TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS collab_request(
    subject TEXT NOT NULL,
    operation TEXT NOT NULL,
    request_id TEXT NOT NULL,
    hash TEXT NOT NULL,
    status INTEGER NOT NULL,
    response TEXT NOT NULL,
    PRIMARY KEY(subject, operation, request_id)
);

CREATE TABLE IF NOT EXISTS collab_event(
    cursor INTEGER PRIMARY KEY,
    space_id TEXT NOT NULL,
    stream TEXT NOT NULL,
    seq INTEGER NOT NULL,
    kind TEXT NOT NULL,
    data TEXT NOT NULL,
    UNIQUE(stream, seq)
);
CREATE INDEX IF NOT EXISTS collab_cooperative_inbox ON collab_event(
    space_id,
    json_extract(data, '$.cooperative_worker_id'),
    json_extract(data, '$.membership_epoch'),
    cursor
) WHERE json_extract(data, '$.cooperative_worker_id') IS NOT NULL;

CREATE TABLE IF NOT EXISTS collab_daemon(
    id TEXT PRIMARY KEY NOT NULL,
    data TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS collab_artifact(
    task_id TEXT NOT NULL,
    id TEXT NOT NULL,
    metadata TEXT NOT NULL,
    bytes BLOB,
    PRIMARY KEY(task_id, id)
);

CREATE TABLE IF NOT EXISTS collab_retained_registration(
    daemon_id TEXT NOT NULL,
    session_id TEXT NOT NULL,
    registration_hash TEXT NOT NULL,
    PRIMARY KEY(daemon_id, session_id, registration_hash)
);
```

同一初始化事务末尾执行的幂等元数据补齐与重启状态降级语句（`initializeCollab`）：

```sql
UPDATE collab_worker SET data = json_set(
    data,
    '$.attach_mode', 'controlled',
    '$.identity_source', 'host_verified',
    '$.display_name', 'Codex · ' || substr(id, 1, 8),
    '$.membership_epoch', 1,
    '$.capabilities.self_pull', json('false'),
    '$.capabilities.self_report', json('true')
) WHERE json_extract(data, '$.attach_mode') IS NULL
    AND json_extract(data, '$.capabilities.exclusive_turn') = 1
    AND json_extract(data, '$.capabilities.input_busy') = 1
    AND json_extract(data, '$.capabilities.bind_existing') = 1;

UPDATE collab_claim SET data = CASE
    WHEN json_extract(data, '$.kind') = 'wake' THEN
        json_set(data, '$.state', 'unknown', '$.router_epoch', COALESCE(json_extract(data, '$.router_epoch'), 0) + 1)
    ELSE json_set(data, '$.state', 'unknown')
END
WHERE COALESCE(json_extract(data, '$.execution_mode'), 'controlled') != 'cooperative'
    AND json_extract(data, '$.state') IN ('claimed', 'started')
    AND (
        json_extract(data, '$.kind') IN ('task', 'wake')
        OR EXISTS(
            SELECT 1 FROM collab_spawn s
            WHERE s.id = json_extract(collab_claim.data, '$.spawn_id')
                AND json_extract(s.data, '$.launch_state') = 'claimed'
        )
    );

UPDATE collab_task SET data = json_set(data, '$.state', 'unknown')
WHERE json_extract(data, '$.state') IN ('accepted', 'running')
    AND json_extract(data, '$.claim_id') != '';

UPDATE collab_task SET data = json_set(data, '$.result_received', json('true'))
WHERE NOT COALESCE(json_extract(data, '$.result_received'), 0)
    AND EXISTS(SELECT 1 FROM collab_event WHERE stream = 'task:' || collab_task.id AND kind = 'result');

UPDATE collab_task SET data = json_set(data, '$.execution_stopped', json('true'))
WHERE NOT COALESCE(json_extract(data, '$.execution_stopped'), 0)
    AND EXISTS(
        SELECT 1 FROM collab_event
        WHERE stream = 'claim:' || json_extract(collab_task.data, '$.claim_id')
            AND (
                kind = 'stopped'
                OR (kind = 'reconcile' AND json_extract(data, '$.evidence.state') IN ('succeeded', 'failed', 'cancelled'))
            )
    );

UPDATE collab_spawn SET data = json_set(data, '$.launch_state', 'unknown')
WHERE json_extract(data, '$.launch_state') = 'claimed';

UPDATE collab_space SET data = json_set(data, '$.state', 'unknown')
WHERE json_extract(data, '$.state') IN ('running', 'waiting_user');
```

### Daemon 本机 SQLite 连接参数与表结构（`server/internal/localstore/store.go`）

Daemon 打开 `daemon.db` 的 URI 查询串：

```text
file:<abs_db_path>?_txlock=immediate&_pragma=busy_timeout(5000)&_pragma=synchronous(FULL)
```

初始化执行的 PRAGMA、严格表与表达式索引 DDL：

```sql
PRAGMA journal_mode = WAL;

CREATE TABLE IF NOT EXISTS CollabInbox (id TEXT PRIMARY KEY, record TEXT NOT NULL) STRICT;
CREATE TABLE IF NOT EXISTS CollabOutbox (id TEXT PRIMARY KEY, record TEXT NOT NULL) STRICT;
CREATE TABLE IF NOT EXISTS CollabRouter (id TEXT PRIMARY KEY, record TEXT NOT NULL) STRICT;
CREATE TABLE IF NOT EXISTS CollabWorker (id TEXT PRIMARY KEY, record TEXT NOT NULL) STRICT;
CREATE TABLE IF NOT EXISTS CollabQueue (id TEXT PRIMARY KEY, record TEXT NOT NULL) STRICT;
CREATE TABLE IF NOT EXISTS CollabLaunch (id TEXT PRIMARY KEY, record TEXT NOT NULL) STRICT;
CREATE TABLE IF NOT EXISTS CollabHost (id TEXT PRIMARY KEY, record TEXT NOT NULL) STRICT;
CREATE TABLE IF NOT EXISTS LocalSession (id TEXT PRIMARY KEY, record TEXT NOT NULL) STRICT;
CREATE TABLE IF NOT EXISTS LocalEvent (id TEXT PRIMARY KEY, record TEXT NOT NULL) STRICT;
CREATE TABLE IF NOT EXISTS LocalDiagnostic (id TEXT PRIMARY KEY, record TEXT NOT NULL) STRICT;
CREATE TABLE IF NOT EXISTS LocalClaimRecovery (id TEXT PRIMARY KEY, record TEXT NOT NULL) STRICT;

CREATE UNIQUE INDEX IF NOT EXISTS CollabExclusiveSession ON CollabWorker(
    json_extract(record, '$.session_id')
) WHERE json_extract(record, '$.state') != 'detached';

CREATE INDEX IF NOT EXISTS LocalOutboxDeliveryKey ON CollabOutbox(
    COALESCE(json_extract(record, '$.claim_id'), json_extract(record, '$.work_id'))
);

PRAGMA user_version = 1;
```

各表 `id` 键规则与 `record` JSON 结构（由 `localstore/store.go` 与 `daemon/*.go` 读写）：

| 表名 | `id` 主键构成 | `record` JSON 核心字段 |
| --- | --- | --- |
| `CollabInbox` | `<work_id>` | 服务端下发的工作项全文，投递类条目附加本机更新的 `delivery_state`（`queued` \| `dispatching` \| `delivered` \| `unsupported` \| `failed` \| `unknown`） |
| `CollabOutbox` | `"cursor"`（水位元数据）；`<claim_id>:<seq>`（认领事件）；`"delivery:<work_id>:<state>"`（投递回执） | `"cursor"` 行：`origin`、`identity`、`cursor`、`server_epoch`、`next_page_cursor`、`pending_epoch`；出站消息行：`id`、`claim_id`、`work_id`、`payload`、`state`（`retry` \| `quarantined`）、`attempts`、`next_attempt_at` |
| `CollabRouter` | `<space_id>` | `id`、`space_id`、`state`、`seq`、`claim_id`、`session_id`、`work_id`、`scope`、`controller_grant`、`credential_pending` |
| `CollabWorker` | `<worker_id>` | `worker_id`、`space_id`、`session_id`、`daemon_id`、`cwd`、`state`、`scope` |
| `CollabQueue` | `<task_id>` | `id`、`space_id`、`worker_id`、`kind`、`state`、`seq`、`claim_id`、`session_id`、`task_id`、`work_id`、`cwd`、`turn_id`、`cancel_requested`、`interrupt_sent`、`credential_pending` |
| `CollabLaunch` | `<spawn_id>` | `id`、`space_id`、`worker_id`、`state`、`seq`、`claim_id`、`work_id`、`launch_id`、`session_id`、`cwd` |
| `CollabHost` | `"native:<claim_id>"` 或 `"completion:<claim_id>"`（兼容只读 `"task:<claim_id>"`） | `native:` 存 `host.Evidence`（`summary`、`claim_id`、`session_id`、`task_id`、`thread_id`、`turn_id`、`source`、`state`、`verified`、`owned`）；`completion:` 存 `result`、`stopped`、`without_result`、`release_pending`、`released` |
| `LocalSession` | `<session_id>` 或 `"cooperative:<session_id>"` | 受控开放会话存 `state`、`host_mode`、`session_id`、`launch_id`、`visible`、`intervenable`、`cwd`；自主登记存 `worker_id`、`space_id`、`session_id`、`daemon_id`、`cwd`、`state`、`membership_epoch`、`attach_mode`、`registration_hash` |
| `LocalClaimRecovery` | `<claim_id>` | 工作页 `claims` 数组展开后的单条活动认领投影 |
| `LocalEvent` | `<outbox_id>` | `claim_id`、`work_id`、`last_seq` |
| `LocalDiagnostic` | `"delivery:<sha256(outbox_id)>"` | `stage`、`attempts`、`next_attempt_at` |

### 本机私有 JSON 文件字段汇总

| 路径（相对 `$CONNIE_HOME`） | 归属模块 | JSON 顶层字段 |
| --- | --- | --- |
| `config/identity.json` | `lifecycle` / `daemon` | `schema_version` (`1`)、`user`、`control`、`daemon_id` |
| `config/server.json` | `lifecycle` / `server` | `mock`、`fixture_bearer`、`executors`、`mock_sources`、`artifact_media_types`、`collab_credentials`（可选 `confirmation_ttl_seconds`、`input_seeds`） |
| `run/instance.json` | `lifecycle` | `schema_version` (`1`)、`runtime` (`"go"`)、`port`、`host_mode` (`"real"` \| `"mock"`)、`backend` (`"app-server"` \| `"exec"`)、`server`（`process_identity`、`config_hash`、`pid`、`generation`、`key`）、`daemon`（`process_identity`、`pid`、`generation`） |
| `user.json` | `cli` (`login`) | `server`、`token` |
| `sessions/<daemon_id>/<session_id>/binding.json` | `cli` (`localSession`) | `membership_epoch`、`session_id`、`space_id`、`worker_id`、`server`、`registration`、`cwd`、`display_name`、`attach_mode`、`state`、`request_id`、`task_id`、`claim_id`、`seq`、`pending_report`、`pending_claim`、`claim_request` |
