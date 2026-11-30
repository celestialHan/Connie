# Server 模块设计

本文说明 Connie 协调服务端（`server/`、`server/internal/app/`、`web/assets.go`）在当前代码中的职责边界、HTTP 入口、协作状态机（Collab v1）、模拟任务信封状态机（F1）、只读观察页与飞书回调校验实现。跨组件整体视图见 [architecture.md](architecture.md)，本机端逻辑见 [daemon.md](daemon.md)，数据库表结构见 [storage.md](storage.md)。

## 模块边界与启动装配

服务端负责鉴权、空间/成员/任务/认领/审批状态机、事件水位推进、用户态响应脱敏，以及服务端 SQLite 与制品目录持久化。服务端不直接拉起本地 Agent 进程，也不跨端共享数据库或本机目录。

### 启动参数与受管门禁

`connie server`（或 `connie server run`）由 `server/internal/app/server.go` 处理，必需参数为 `--listen`、`--db`、`--artifacts` 与 `--config`，可选 `--managed-generation`。

- **受管模式门禁**：当环境变量 `CONNIE_MANAGED_INSTANCE` 非空时，启动器校验该变量与 `--managed-generation` 均为 64 位小写十六进制串，将进程 `umask` 设为 `0077`，并阻塞读取标准输入单字节门禁（须为 `0x01`）；未收到有效门禁字节时以 `startup_cancelled` 退出，避免父进程写完清单前暴露监听端口。若同时设置了 `CONNIE_MANAGED_LOG`，结构化日志改写至受管轮转文件（见 [daemon.md](daemon.md#状态查询健康诊断与日志白名单)），否则默认输出到 `stderr`。
- **配置全量预校验（`ParseConfig`）**：打开存储前先用严格 JSON 解码器校验整个配置文件。必填字段为 `mock`、`fixture_bearer`、`executors`、`mock_sources`、`artifact_media_types`；可选字段为 `collab_credentials`、`confirmation_ttl_seconds`（默认 `600`，范围 `1..1800`）与 `input_seeds`。配置解析器拒绝重复执行端、重复 Agent、与 `fixture_bearer` 或 `executors` 重叠的协作凭据摘要，以及超出 `32 MiB` 或媒体类型不在白名单内的输入种子。
- **单实例初始化（`server.Open`）**：每次打开实例生成随机 `serverEpoch`，探测 `--artifacts` 目录可写性（创建并删除 `.probe-*`），以单连接（`MaxOpenConns(1)`）打开 SQLite，并在单个事务内幂等执行 F1 建表、`task.source_kind` 迁移、`agent` 注册同步以及 `collab_*` 建表与启动恢复更新（见 [storage.md](storage.md#存储字段设计)）。
- **管理辅助子命令**：`app.Run` 同时承载 `--check-pidfd`、`--signal-managed`、`--check-sqlite`、`--probe-sqlite-write`、`--check-config` 与 `--hold-lock` 六个内部诊断/锁辅助入口，供测试或外部管理脚本调用。

### HTTP 处理器分层与连接级防护

`http.Server` 配置 `ReadHeaderTimeout=5s`、`ReadTimeout=2m`、`WriteTimeout=2m`、`IdleTimeout=1m`；`net/http` 运行时错误统一脱敏记为 `http.runtime_error`。请求依次经过三层处理器：

1. **受管控制包装层（`managedHandler`）**：仅当 `CONNIE_MANAGED_INSTANCE` 非空时启用：
   - `POST /_connie/shutdown`：校验 `X-Connie-Challenge`（64 位十六进制）与 `X-Connie-Shutdown == HMAC-SHA256(key, "stop:" + challenge)`，通过后返回 `202` 与 `X-Connie-Instance: HMAC-SHA256(key, "stopping:" + challenge)` 并触发优雅停机（10s 超时）。
   - `GET /workbench/host.json`：返回 `{"host_mode": "mock"|"real"|"unknown"}`（读取 `CONNIE_HOST_MODE`）。
   - `GET /healthz`：若携带合法 `X-Connie-Challenge`，在响应头附加 `X-Connie-Instance: HMAC-SHA256(key, challenge)` 供本机管理层验证实例归属，随后继续执行底层健康检查。
2. **前端静态资源包装层（`web.Handler`）**：仅按精确路径白名单匹配 `/observe/`、`/observe/app.css`、`/observe/app.js`、`/workbench/`、`/workbench/workbench.css`、`/workbench/workbench.js` 六个嵌入资源，强制 `GET`、无查询参数、无请求体，并注入严格 CSP（`default-src 'none'; script-src 'self'; style-src 'self'; connect-src 'self'; form-action 'self'; base-uri 'none'; frame-ancestors 'none'`）、`Cache-Control: no-store`、`X-Content-Type-Options: nosniff` 与 `Referrer-Policy: no-referrer`。
3. **业务核心处理器（`Server.ServeHTTP`）**：所有响应默认设置 `Cache-Control: no-store`，按路径前缀分流至 `/observe/v1`、`/v1/collab`、`/healthz`、`/fixture/*` 与 `/v1/*`。`GET /healthz` 对 SQLite 执行 `PingContext` 并在制品目录写入临时探针文件，成功后返回 `200 {"ok":true}`。任何携带观察页 Cookie `__Host-connie_observer` 的请求访问 `/v1/collab`、`/v1/*` 或 `/fixture/*` 均直接拒绝（`403`）。

## 协作协议面（`/v1/collab` 与 `/v1/collab/workbench`）

协作接口定义于 [contracts/collab-v1/index.schema.json](../../contracts/collab-v1/index.schema.json)，由 `server/collab_http.go`、`collab.go`、`collab_cooperative.go`、`collab_user.go` 与 `collab_work.go` 实现。所有 `/v1/collab` 响应头均附带 `X-Connie-Server-Epoch: <serverEpoch>`。`GET /v1/collab/wake` 固定返回 `409 not_ready`（`ws_wakeup=false`、`http_fallback=true`），指示客户端采用 HTTP 轮询。

### 角色鉴权、短时凭据与幂等重放

协作协议划分 `user`、`daemon`、`router`、`worker` 四种角色，请求在单个 SQLite 写事务内完成认证、路径授权、参数校验与业务执行：

- **引导凭据与短时角色凭据**：
  - `user` 与 `daemon` 引导凭据由配置项 `collab_credentials` 提供 SHA-256 摘要（`bearer_hash`），服务端内存不保存明文配置哈希字段。`daemon` 引导凭据绑定 `daemon_id`、`owner_id` 与目录/动作授权范围 `scope`。
  - `router` 与 `worker` 短时凭据仅能由已认证的 `daemon` 调用 `POST /v1/collab/tokens` 签发，有效期固定为 30 分钟（`collabTTL`）。凭据值由 `HMAC-SHA256(daemon_secret, ["token", nonce])` 派生；`collab_token` 表以凭据 SHA-256 摘要为主键保存授权上下文，`collab_request` 幂等表只存 `nonce`，发生重放时由同一 `daemon` 现场重算明文，数据库中不保存可逆 Bearer。
  - `worker` 凭据强制绑定签发时的 `server_epoch`：其中空间创建凭据绑定 `create_request` 与 `scope`；受控成员凭据绑定 `membership_epoch` 与 `attach_proof_hash`（任务凭据另绑定 `task_id` 与 `claim_id`；若原生 Worker 已退出、Daemon 省略 `attach_proof_hash` 为已落盘结果补签凭据，服务端从同一控制端的历史任务签发记录核验绑定，并将允许命令收窄为仅 `spaces/:space/tasks/:task/reports`）；自主成员凭据（`attach_mode=cooperative`）绑定 `membership_epoch` 与本地登记授权，当凭据过期或 `server_epoch` 变更时返回 `403` 并附响应头 `X-Connie-Credential-Stale: true` 供客户端续签。
  - `router` 凭据绑定空间当前最新的活跃 `wake` 认领（`state` 为 `claimed` 或 `started` 且 `rewake_required != true`）、`router_epoch` 及已绑定的 `session_id`。
- **回环工作台免密用户态（`/v1/collab/workbench/*`）**：`BaseContext` 在监听套接字建立时记录监听地址是否为 `127.0.0.1` 或 `::1`。仅当匹配 `workbench/` 子路由、监听地址为回环、`Host` 为 `127.0.0.1`/`localhost`/`[::1]` 且未携带 `Authorization` 头时，服务端注入 `{"role":"user","subject":"local-user"}`；`workbench/` 下的 `POST` 请求另须携带唯一同源 `Origin` 且不含 `Sec-Fetch-Site: cross-site`。显式携带 `Authorization` 或访问非回环监听地址时走常规 Bearer 认证。
- **范围收敛与命令白名单**：`within` 与 `narrower` 用 `filepath.Rel` 校验目标目录位于授权 `scope.directories` 之内且 `actions` 为子集；非 `daemon` 角色请求还须命中凭据 `commands` 路由白名单。
- **写请求持久幂等（`collab_request`）**：所有 `POST` 请求须为 `application/json`（`<= 1 MiB`）且含非空 `request_id`。服务端按角色、主体、Daemon、（适用时的）`membership_epoch` / `task_id` / `claim_id` / `daemon_secret` / `daemon_instance_id` 计算 `subject` 摘要，结合 `(route.path, params)` 与 `request_id` 查 `collab_request`。同键同内容返回原结果（并对 `tokens`、`claims`、`spawns/:spawn/consume`、`approvals/:spawn`、`cooperative-registrations` 等复核当前有效状态）；同键不同内容对自主请求返回 `409 request_conflict`，其余返回 `409 conflict`。

### 空间、成员与唤醒状态机

- **空间状态流转**：
  - `POST /v1/collab/spaces`（`worker` 角色，请求 `request_id` 须等于凭据中的 `create_request`）创建空间，初始状态为 `awaiting_attach`，记录 `initiator`、`owner_id`、`daemon_id` 与收敛后的 `scope`。
  - 首个成员挂载后，`awaiting_attach` 转为 `ready`。
  - Daemon 认领 `wake` 或受控 `task` 后进入 `running`；每个 `daemon_id` 处于 `running`、`waiting_user`、`unknown` 的空间总数上限为 `3`。
  - Router 调用 `POST /spaces/:space/decisions` 或受控 Worker 调用 `POST /spaces/:space/questions`（或提交 `kind=blocked` 报告）且空间非 `unknown` 时进入 `waiting_user`。
  - 所有在途任务归零且无 `attached` 成员时，`settleSpace` 将 `ready`/`running`/`waiting_user` 空间回退至 `awaiting_attach`。
  - Router 调用 `POST /spaces/:space/finish` 时，要求无 `accepted`/`running`/`unknown` 任务且空间不为 `unknown`/`finished`，提交后状态置为 `finished`，并将该空间全部 `wake` 认领置为 `completed`。
- **受控成员挂载（`POST /spaces/:space/attachments`）**：仅支持 `tool="codex"`（`claude_code` 返回 `409 not_ready`）。要求所属 Daemon 已通过 `POST /daemons/:daemon/capabilities` 申报 `bind_existing`、`input_busy`、`exclusive_turn` 与 `codex` 工具，且请求中的 `attach_proof` SHA-256 摘要与短时凭据中的 `attach_proof_hash` 一致。同一 `(daemon_id, tool, session_id)` 至多允许一个非 `detached` 成员。成员重新挂载时 `membership_epoch` 递增。
- **发起人唤醒（`POST /spaces/:space/wake`）**：仅空间 `initiator` 在 `attached` 状态下且空间处于 `ready` 或 `running` 时可调用。若前序 Router 认领尚未 `completed`，生成的 `wake` 通知标记 `notification_only=true`，仅作消息投递而不可用于新拉起 Router。
- **成员退出（`POST /spaces/:space/workers/:worker/detach`）**：若该成员仍有已认领未结任务（`claim_id != ''` 且状态为 `accepted`/`running`/`unknown`），成员状态置为 `detaching`，待最后一个任务结束（`releaseTask`）时自动转为 `detached`；否则直接置为 `detached`。

### 工作分页、认领事件与受控任务结算

#### 工作扫描与分块读取（`GET /daemons/:daemon/work`）

Daemon 传入 `after`（上次完整水位）与可选 `limit`（默认 `50`，范围 `1..100`），或传入 HMAC 签名的续页 `cursor`：

1. 首请求固定当前属于该 `(daemon_id, owner_id)` 的最大事件游标 `Upper`，候选集联合三类记录并按 `cursor` 升序排列：
   - `cursor > max(Position, After) && cursor <= Upper` 的非 `spawn` 事件；
   - `cursor <= After` 区间内仍未被认领且非 `notification_only` 的 `task` / `wake` 事件；
   - 当前已 `approved`、`launch_state='not_started'` 且未过期的 `spawn` 通知（现场注入绑定 `spawn_id`、`binding_hash`、`work_id` 的 HMAC `approval_ticket`）。
   - 带有 `cooperative_worker_id` 的自主成员专属事件不会进入 Daemon 工作页。
2. 事件扫完后，尾部按 `claim_id` 升序附加该控制端名下未结的受控 `collab_claim` 记录（用于对账恢复）。
3. 单页响应预算为 `256 KiB - 4 KiB`。超出预算的单个工作项或认领在页内替换为 `{"work_id"| "claim_id", "detail_cursor"}`；Daemon 凭 `detail_cursor` 分块拉取 `96 KiB` Base64 切片，响应附带完整字节长度 `length` 与全文 SHA-256 `digest`（`workChunk`）。仅当 `scan_complete=true`（`has_more=false`）时，`checkpoint_after`（及同值 `next_cursor`）才推进到 `Upper`。

#### 受控 Worker 审批与票据消费

- Router 调用 `POST /spaces/:space/spawns` 提交 `role`、`cwd`、`tool="codex"`、`reason`，服务端生成 30 分钟有效期的 `pending` 记录并计算 `CollabSpawnBinding` 摘要。
- 用户通过 `GET /approvals` 查看名下待批项（读取时惰性将超时项置为 `expired`），通过 `POST /approvals/:spawn` 提交 `decision`（`approve` | `reject`）与匹配的 `binding_hash`；若已超时则先持久化 `expired` 再返回 `410`。批准后写入 `notice:<work_id>` 事件。
- Daemon 须申报 `background_spawn=true` 与 `orphan_reconcile=true` 方可调用 `POST /claims` 认领 `spawn`，随后调用 `POST /spawns/:spawn/consume` 校验 `approval_ticket`、`binding_hash` 与 `daemon_instance_id`。首次消费将 `launch_state` 置为 `claimed` 并分配 `launch_id`（`grant_outcome="granted"`）；重复消费返回 `already_consumed` 或 `unknown`。
- Daemon 经 `POST /claims/:claim/events` 提交 `started`（记录 `session_id`）与 `bound`（校验已挂载 `worker_id` 的空间、会话与目录后完成认领）。

#### 认领事件与受控任务结算

- **任务派发与认领**：Router 调用 `POST /spaces/:space/tasks` 创建 `accepted`（`queued=true`）任务。受控任务由 Daemon 调用 `POST /claims` 认领（须满足 `input_busy=false`、`exclusive_turn=true`，且同一 Worker 无其他在途已认领任务）。若任务在认领前已收到 `cancel`：
  - Daemon 携带 `revoked_before_start=true` 认领时，任务直接结算为 `cancelled`、认领置为 `completed`；
  - 重放原 `claimed` 认领但尚未产生 `turn_id` 且已锁存取消时，服务端返回 `409 task_cancel_pending`。
- **认领事件流（`POST /claims/:claim/events`）**：按 `claim:<id>` 流从 `seq=1` 连续递增，支持 `started`、`bound`、`stopped`、`unknown`、`failed`、`resumed`、`cancel_ack`、`reconcile`：
  - 受控任务在未产生 `turn_id` 且处于 `claimed`/`unknown` 时，可凭 `kind=failed` 与 `evidence.not_started=true` 结算为 `failed`（若 `cancel_requested=true` 则结算为 `cancelled` 且标记 `revoked_before_start=true`）。
  - `started` 绑定 `turn_id` 并将任务与认领推进到 `running`/`started`。
  - `stopped` 或终态 `reconcile` 校验匹配的 `(task_id, claim_id, session_id, turn_id)`，将任务置为对应终态（`succeeded` | `failed` | `cancelled`）、`execution_stopped=true`、认领置为 `completed`。
- **任务报告与双事实对账（`POST /spaces/:space/tasks/:task/reports`）**：按 `task:<id>` 流从 `seq=1` 连续写入 `progress`、`blocked` 或 `result`。提交 `result` 前须确认 `artifact_ids` 引用的全部制品已在 `collab_artifact` 中上传字节（单制品 `<= 32 MiB`，单任务累计 `<= 64 MiB` 且不超过 `256` 个），随后标记 `result_received=true` 并发出 `result_available` 通知。若受控任务的 `result` 报告终态与 `stopped`/`reconcile` 停止证据终态不一致，服务端保留两份记录并置 `result_conflict=true`。
- **消息与投递回执**：用户通过 `POST /spaces/:space/messages` 发送消息，通过 `POST /spaces/:space/inbox/:item/replies` 回复 `question` 或 `decision`（单条通知仅允许回复一次）；Router 通过 `POST /spaces/:space/messages/:item/replies` 回复用户消息或自主成员提问。Daemon 投递后向 `POST /daemons/:daemon/receipts` 提交 `delivered`、`unsupported`、`failed` 或 `unknown` 回执，`delivered` 回执强制核验目标 `session_id`（`steer` 另核验 `turn_id`，Router 投递另核验 `claim_id`）。

### 已有会话自主协作协议

自主模式（`attach_mode="cooperative"`）面向外部已有本地会话，声明能力固定为 `self_pull=true`、`self_report=true`，而 `bind_existing`、`input_busy`、`exclusive_turn`、`steer_supported` 均为 `false`（对其调用 `steer` 返回 `409 capability_unavailable`）：

1. **本地登记（`POST /spaces/:space/cooperative-registrations`）**：由 `daemon` 角色提交 `cs_` 前缀逻辑会话 ID、`cwd`、`registration_hash` 与 `display_name`。显示名按 UAX #15 做 NFC 归一化（`server/display_name_nfc.go`）、去除首尾 ASCII 空格并校验字符集与长度（`<= 64` 码点、`<= 256` 字节）。`collab_retained_registration` 持久记录已用过的 `(daemon_id, session_id, registration_hash)`，阻止同一逻辑会话重用历史登记密钥。若空间原为 `awaiting_attach`，自动推进至 `ready` 并在无待领唤醒时补发一条 `wake`。
2. **专属收件箱与确认**：派发给自主成员的 `task`、Router/用户的 `reply` 以及 `cancel` 事件均携带 `cooperative_worker_id` 与 `membership_epoch`。成员通过 `GET /spaces/:space/workers/:worker/inbox?after=N` 分页拉取当前代次收件项（每页上限 `50` 条且不超过 `256 KiB - 1 KiB`），通过 `POST .../inbox/:item/ack` 写入 `cooperative-ack:<stream>` 事件，使对应回复在收件箱与用户日志中投影为 `delivery_state="read"`。每次携带自主凭据成功请求都会更新成员 `last_seen_at`。
3. **两阶段认领准备与自报结案**：
   - 认领前由 Daemon 调用 `POST /spaces/:space/tasks/:task/cooperative-prepare`：不带 `cwd` 时返回任务 `scope`、Daemon `grant` 与成员登记 `cwd`；带 `cwd` 二次确认通过后写入 `execution_checked_until = now + 60_000`。
   - 成员在 60 秒窗口内调用 `POST /spaces/:space/workers/:worker/claims` 认领任务（每名成员同时至多持有一项在途任务），任务直接进入 `running`、认领置为 `started`。
   - 终态报告必须附带 `self_report` 证据（校验 `task_id`、`claim_id`、`session_id`、`membership_epoch` 与 `work_finished=true`），提交后将任务置为对应终态、认领置为 `completed`，并记录 `completion_basis="self_report"`、`self_reported_finished=true`。退出或取消未认领的自主任务时直接撤销并通知 Router。

### 重启降级与状态对账

- **启动时保守降级**：`initializeCollab` 在每次打开数据库时，将所有非 `cooperative` 且处于 `claimed`/`started` 的 `task`/`wake` 认领（以及关联 `launch_state='claimed'` 的 `spawn` 认领）置为 `unknown`（`wake` 认领同时递增 `router_epoch`），将已认领的 `accepted`/`running` 任务置为 `unknown`，将 `launch_state='claimed'` 的启动置为 `unknown`，将 `running`/`waiting_user` 空间置为 `unknown`，并从历史 `collab_event` 回填缺失的 `result_received` 与 `execution_stopped`。
- **恢复顺序约束**：当空间因断连或重启进入 `unknown` 且旧 Router 标记 `rewake_required=true` 时，Server 要求先通过任务认领事件消除该空间下全部 `state='unknown'` 的任务（对账恢复为 `running` 或结算终态），随后才允许结算或恢复 Router 认领并按当前成员与在途任务重新收敛空间状态（`settleRouter`）；非当前 `server_epoch` 的旧运行态 `reconcile` 事件仅保留事件序号连续性而不恢复运行态。

### 用户态投影与凭证脱敏

`user` 角色读取空间、任务、成员、制品与日志时，仅投影公开字段（如 `project_id = space_id`，隐去完整 `cwd` 与原生 `session_id`）。成员展示名按「安全 `session_name` -> `display_name` -> 最新绑定 `spawn.role` -> 在途任务 `title` -> `<工具名> · <目录尾段>` -> `成员 #<worker_id 末 6 位>`」顺序推导（`workerSessionName`）。

事务提交后，服务端对返回给 `user` 的自由文本字段（`goal`、`summary`、`question`、`instruction`、`reason`、`text`、`cwd`、`role`、`session_name`、`display_name`、`title`）执行出站脱敏（`redactUserResponse`）：遮蔽不区分大小写的 `Bearer ...` 文本，按 `bearer_segments` 段数（兼容无段数旧配置的前缀滚动哈希）匹配并替换引导凭据，并通过主键关联批量查验文本中的 64 位十六进制串是否命中 `collab_token` 摘要，命中则替换为 `[redacted]`，存储层原始记录与公开业务 ID 保持不变。

## F1 任务信封与模拟入口面

F1 任务信封接口遵循 [contracts/v1.schema.json](../../contracts/v1.schema.json)，由 `server/wire.go`、`http.go`、`task.go`、`events.go` 与 `artifacts.go` 实现，服务于模拟注入与外部执行端契约验证：

- **严格线格式与规范化哈希（`wire.go`）**：请求必须为 `Content-Type: application/json`（可选 `charset=utf-8`）且 `Content-Encoding` 为空或 `identity`，体积上限 `1 MiB`。解码前先校验合法 UTF-8 与转义代理对，最大嵌套深度 `16`，拒绝重复键，数值须为不超过 `9007199254740991` 的无符号整数。规范化哈希使用类型长度前缀编码（字符串 `s<len>:<raw>`、数组 `a<len>:...`）：
  - `dispatchHash` 计算 `["connie:f1:task", target, instruction, input_artifacts, [workdir, action_scope]]` 的 SHA-256；
  - `confirmationHash` 计算 `["connie:f1:confirmation", task_id, content_hash, target, expires_at_decimal]` 的 SHA-256。
- **路由与模拟开关边界**：
  - `POST /fixture/feishu` 与 `GET /fixture/tasks/{id}`：仅当 `config.mock == true` 且携带精确匹配的 `fixture_bearer` 时可用（`mock == false` 时返回 `404`）。`POST /fixture/feishu` 接收 `dispatch`、`confirmation` 与 `cancel_request` 信封，核对预登记 `mock_sources`、全局唯一 `(task.id, task.source_ref)`、输入种子配额及无副作用 `Router.Route` 透传；需要确认的任务生成 `pending` 门禁，超时返回 `410` 前先在事务内持久化 `expired`；`cancel_request` 永久锁存取消意图，阻止后续消费待确认门禁。
  - `GET /v1/poll?executor_id=ID&agent_id=ID`：校验执行端 Bearer 与已注册 `(executor_id, agent_id)` 组合。`config.mock == false` 时直接返回空消息列表；`mock == true` 时按 `task_id` 升序返回 `Eligible == true` 任务的初始 `dispatch`（当 `last_event_seq == 0`）及未终态 `cancel_request`，单次响应上限 `1 MiB`，读取不消费消息。
  - `POST /v1/events`：仅在 `mock == true` 下访问模拟任务，接收 `status`、`result` 与 `sync` 信封。连接内通过 `ConnContext` 拦截同 `(bearer, message_id)` 的不同内容重放；跨连接通过任务内 `(type, idempotency_key)` 持久幂等去重。`status` 与 `result` 按 `event_seq = last_event_seq + 1` 连续推进（初态必须为 `accepted`，终态 `status` 后可接同状态同证据的 `result`，未启动撤销使用 `start_revoked`，运行中中断使用 `interrupted`）。首次提交 `result` 时校验所有引用制品已落盘并通过 `Sender.Outcome` 记录模拟回执（`sent` | `unknown`），重放抑制二次外投。`sync` 仅校验本地水位与已知前缀一致性，不消耗序号也不推进终态。
  - `POST /v1/artifacts/manifest` 与 `PUT/GET /v1/artifacts/{task_id}/{artifact_id}`：执行端先提交制品清单，再通过 `PUT` 上传 `application/octet-stream` 字节。服务端在制品目录暂存 `blob-*` 临时文件，校验长度（单制品 `<= 32 MiB`、单任务累计 `<= 64 MiB`）与 SHA-256 后改为 `0400`、`fsync` 文件与目录，并在事务内写入 `artifact.storage_key`；下载时通过 `os.OpenRoot` 打开并重验长度与 SHA-256 后流式返回。

## 只读观察页接口与飞书回调校验器

### 观察页只读 API（`/observe/v1`）

实现位于 `server/observer.go` 与 `observer_read.go`，详细约束见 [OBSERVER.md](../../server/OBSERVER.md)。当前 `connie server` CLI 未注入 `ObserverConfig`，默认返回 `503 observer_disabled`；可信 Go 宿主可通过 `Options.Observer` 或 `(*Server).SetObserverConfig` 动态启用或轮换策略（要求 HTTPS `Origin`、`Scope="production"`，且凭据摘要不得与 `fixture_bearer` 或 `executors` 重合）：

- **传输与会话安全**：所有 `/observe/v1/*` 请求强制要求直连 TLS（`r.TLS != nil`）。`POST /observe/v1/session` 强制同源 `Origin`，校验证书凭据摘要（全进程每分钟最多允许 8 次失败，超限返回 `429` 与 `Retry-After`），成功后签发 `15 分钟` 有效期的 `__Host-connie_observer` Cookie（`Secure`、`HttpOnly`、`SameSite=Strict`，最多保留 64 个会话）。
- **只读快照与句柄**：提供 `GET /observe/v1/tasks`（列表快照）、`GET /observe/v1/tasks/{t_id}`（当前详情或带 `snapshot_id` 的快照详情）与 `GET /observe/v1/tasks/{t_id}/events`（持久化 `status`/`result` 事件流及缺序覆盖率 `coverage`）。仅当 `ProductionConnected=true` 时才从 SQLite 只读事务查询 `task.source_kind='production'` 的记录（当前仓库尚无写入 `production` 行的业务入口），任务 ID 映射为不透明的 `t_<sha256>`。快照有效期 `5 分钟`（过期后保留最多 `10 分钟` 元数据以区分 `410 cursor_expired` 与 `400 invalid_cursor`），全局上限 `32` 个快照、`8 MiB` 投影内存、`2048` 个续页游标（单会话最多 `4` 个快照、`128` 个游标）。

### 飞书回调校验库方法（`VerifyFeishu`）

实现位于 `server/feishu.go`（详见 [FEISHU.md](../../server/FEISHU.md)）。当前 HTTP 路由器未挂载生产飞书回调路径，仅以 Go 方法 `(*Server).VerifyFeishu(appID, r)` 向宿主暴露：

- 支持无签名明文三字段 `url_verification` 挑战，以及带 `X-Lark-Request-Timestamp`（±5 分钟窗口）、`X-Lark-Request-Nonce`、`X-Lark-Signature`（`SHA256(timestamp + nonce + EncryptKey + rawBody)`）的签名 V2 明文或 AES-256-CBC `encrypt` 密文回调。
- 验签通过后在 SQLite 事务内清理过期记录并向 `feishu_nonce(app_id, nonce, expires_at)` 插入随机数防止窗口内重放（重放返回 `409 conflict`）。
- 归一化 V2 `im.message.receive_v1` 用户消息，以及通过 `FeishuConfirmationResolver` 反查服务端原始卡片绑定、复算 `dispatchHash` 与 `confirmationHash` 的 `card.action.trigger` 确认动作；该方法本身不入队任务也不修改任务确认状态。

## 结构化日志与公共错误码

### 日志脱敏规范

`server/logging.go` 默认使用 `log/slog` JSON 处理器输出 `component="server"` 与固定事件名（详见 [LOGGING.md](../../server/LOGGING.md) 与 [日志规范](../engineering/code-review.md)）。F1 链路关联 `task_id_hash`、`message_id_hash`、`executor_id_hash`、`agent_id_hash`、`threadId_hash`、`turnId_hash` 与正整数 `event_seq`；Collab 链路记录 `collab.request` 事件及 `space_id_hash`、`claim_id_hash`、`spawn_id_hash`、`request_id_hash`、`daemon_id_hash`、阶段（`authenticate` | `authorize` | `decode` | `transaction`）与耗时 `elapsed_ms`。所有标识符摘要均按原始 UTF-8 字节计算 `"sha256:" + hex(SHA256(raw))`，禁止记录凭据、正文、路径或原始错误文本。

### 标准 HTTP 错误映射

除观察页专用错误码外，`server/errors.go` 与 `collab_cooperative.go` 定义的公共错误响应结构为 `{"code": "...", "message": "..."}`：

| HTTP 状态码 | `code` | 触发条件 |
| --- | --- | --- |
| `400` | `invalid_request`、`unsupported_version`、`invalid_display_name` | JSON 语法/结构非法、路径或查询参数不合规、信封版本非 `1`、显示名归一化校验失败 |
| `401` | `unauthorized` | 缺少合法 Bearer 凭据（F1 / Fixture 入口） |
| `403` | `unauthorized` | 凭据无效/过期、跨空间/跨所有者越权、目录超出 `scope`、命令不在角色白名单（自主凭据过期另附 `X-Connie-Credential-Stale: true`） |
| `404` | `not_found` | 资源不存在，或 `mock=false` 时访问模拟入口 |
| `405` | `method_not_allowed` | HTTP 方法与路由不匹配 |
| `409` | `conflict`、`hash_conflict`、`not_ready`、`task_cancel_pending`、`request_conflict`、`result_conflict`、`event_conflict`、`sequence_gap`、`binding_conflict`、`capability_unavailable` | 幂等重放内容不一致、固定哈希冲突、前置条件未就绪、认领前已取消、事件缺序或终态冲突、自主会话绑定冲突或不支持 `steer` |
| `410` | `expired` | F1 任务确认门禁或受控 Spawn 审批已超时 |
| `413` | `too_large` | 请求体超过 `1 MiB`、单制品超过 `32 MiB`、单任务制品超过 `64 MiB`（或 Collab 超过 `256` 个）、自主收件项超限 |
| `415` | `unsupported_media_type` | `Content-Type`、`Content-Encoding` 或制品媒体类型不在允许集合 |
| `422` | `invalid_hash` | F1 派发内容哈希或上传制品字节长度/SHA-256 摘要不匹配 |
| `503` | `unavailable` | SQLite 事务、磁盘探针或未分类内部异常 |
