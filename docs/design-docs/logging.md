# 日志只记录可关联的诊断事实

## 业务证据保存在任务记录中

日志帮助定位请求、队列、存储和执行阶段。授权、执行终态和 ACK 以持久记录为准。日志失败不得改变业务事务或执行结果，也不得重新触发任务。日志管道的 EPIPE 只影响诊断。网络写入结果不明时，按原幂等键补报同一持久操作。见[恢复](recovery.md)。

## 字段由项目选择并按事件解释

| 范围 | 现行字段和含义 |
| --- | --- |
| 两端基础字段 | `time`、`level`、`component`、`event`。Go 默认 JSON 还用同一个事件名作为 `msg`。Node 时间用 UTC ISO 8601。 |
| 两端可选字段 | 下文六个关联摘要和 `event_seq`。失败时按调用点或固定分类输出 `reason` 与适用的数字 `http_status`。 |
| Go 按事件补充 | 受控状态与证据，如 `execution_state`、`evidence`、`last_event_seq`、`message_count`、`published` 和 `existing`。观察日志按独立事件记录。Go 调用点选择字段，`Server.log` 还接受调用方传来的属性。新增调用须审查属性和取值。 |
| Node 按事件补充 | 按名称选择事件，未登记事件归为 `unknown_event`。SQLite 事件可带固定 `phase`。项目只投影允许字段，再用 Pino redact 移除原标识及常见敏感键。 |

禁止写入请求或响应正文、原始 URL 和请求头、原始错误、凭据或签名材料、卡片和任务指令、文件字节及本机路径、内容摘要或制品摘要。使用不含敏感含义的标识。Go 自定义 logger 的输出策略由注入者负责。Pino redact 是第二道保护，事件字段仍由项目投影，错误只输出固定原因。见 [Go 日志实现](../../server/logging.go#L61-L111)、[Node 事件与原因](../../local/logging.mjs#L4-L48)及[投影与脱敏](../../local/logging.mjs#L122-L177)。

| 阶段 | Go 事件和固定原因 | Node 事件和固定原因 |
| --- | --- | --- |
| 启动和 SQLite | `server.starting`、`sqlite.ready`、`server.ready`、`server.restarted`、`http.listening`、`server.closed`。失败包括 `server.start_failed`、`sqlite.transaction_failed`、`sqlite.close_failed`、`process.failed` 和 `http.runtime_error`。事务原因有 `begin`、`commit`、`rollback`。 | `cli_startup`、`cli_exit`、`cli_error`、`cli_retry`。SQLite 用 `sqlite_stage_ok` 或 `sqlite_stage_failed`，阶段为 `open`、`begin`、`commit`、`rollback` 或 `close`。失败原因如 `sqlite_commit_failed`。 |
| 请求、授权和轮询 | `dispatch.accepted`、`confirmation.pending`、`confirmation.approve`、`confirmation.deny`、`confirmation.expired`、`cancel_request.accepted`、`task_view.accepted`、`poll.accepted` 和 `poll.message`。拒绝用 `<operation>.rejected`，原因如 `unauthorized`、`outside_scope`、`invalid_request`、`invalid_hash`、`hash_conflict`、`conflict` 和 `expired`。飞书验证有 `feishu.accepted`、`feishu.rejected`，原因如 `signature_invalid`、`signature_stale`、`token_mismatch` 和 `nonce_replay`。 | `poll_started`、`poll_received`、`poll_failed`、`dispatch_persisted`、`dispatch_replayed` 和 `ingest_rejected`。原因如 `invalid_reference`、`oversized_id` 和 `hash_conflict`。 |
| 执行、取消和回报 | `status.accepted`、`result.accepted`、`sync.accepted`、`sync.rejected`。首次回复和重放分别看 `reply.sent`、`reply.unknown`、`reply.replay_suppressed`。模拟 `reply.sent` 对应已保存的模拟回执。 | `start_claimed`、`status_running`、`result_persisted`、`outbox_send`、`event_acknowledged`、`outbox_retry`、`sync_conflict` 和 `restart_unknown_no_auto_start`。取消看 `result_start_revoked`、`interrupt_requested`、`interrupt_returned`、`cancel_terminal` 和 `interrupt_terminal_race`。中断响应仅证明受理。错误分类含 `invalid_ack`、`conflict`、`fatal`、`operation_failed`。 |
| 制品 | `artifact_manifest.accepted`、`artifact_upload.accepted`、`artifact_download.accepted` 和 `artifact_download.failed`。失败原因含 `artifact_hash_mismatch`、`artifact_size_mismatch`、`artifact_size_limit`、`artifact_quota_exceeded`。上传的 `published` 区分新发布和重用已验证副本。 | `artifact_input_rejected`、`artifact_output_rejected` 和 `artifact_publish_rejected`。固定原因含 `hash_mismatch`、`size_mismatch`、`size_limit`、`unsafe_path`、`quota_exceeded`、`media_type` 和 `duplicate_id`。 |

INFO 用于里程碑，WARN 用于拒绝、可恢复失败或未决状态，ERROR 用于服务或操作失败。锁定业务状态时，应先查事务与事件。SQLite 成功日志只在对应阶段成功后输出。阶段清单和使用示例见 [Server 日志说明](../../server/LOGGING.md#L3-L31)及 [Node 日志说明](../../local/LOGGING.md#L8-L38)。

## 以相同的原字节关联两端日志

六个键为 `task_id_hash`、`message_id_hash`、`executor_id_hash`、`agent_id_hash`、`threadId_hash`、`turnId_hash`。计算方式是 `"sha256:" + lowercase_hex(SHA256(raw_UTF8_bytes))`。不去空白、不改大小写、不做 Unicode 归一化。无值、空值、非法 Unicode 或超过 1024 UTF-8 字节的标识只省略该键。`event_seq` 只记录正安全整数。先按 `task_id_hash` 查同一任务，再用 `message_id_hash` 和 `event_seq` 核对发送与 ACK。日志摘要用于诊断关联。它不匿名化数据，也不能授予权限。协议中的 `content_hash` 和 `binding_hash` 有各自的校验语义。见 [Go 摘要](../../server/logging.go#L65-L78)、[Node 摘要](../../local/logging.mjs#L154-L167)和[协议](protocol.md)。

## Go 和 Node 的输出失败处理不同

**Go 现行。** 默认 `log/slog` JSON Handler 向 stderr 写单行 JSON。`Options.Logger` 可注入 logger，业务调用带 `component=server`，事件名也作为 `msg`。当前未实现定制 EPIPE 处理、背压、健康计数或日志退出排空。默认 slog 调用不向业务返回 Handler 写错误，当前也没有据此报告日志健康的路径。见 [默认 logger](../../server/logging.go#L13-L16)、[注入入口](../../server/store.go#L40-L66)和[进程接线](../../server/internal/app/server.go#L22)。

**Node 现行。** [包清单](../../package.json#L6-L8)声明 Pino 10.4.0，[锁文件](../../package-lock.json#L109-L114)锁定 SonicBoom 4.2.1。默认目标在 fd 2 异步写，`maxLength` 为 32 KiB，`minLength` 为 0，不使用传输 worker，也没有额外队列。原始目标返回 `write(false)` 后丢弃 INFO，直到收到 `drain`。WARN 和 ERROR 可用剩余缓冲。注入的 Writable 在背压时暂停全部级别。超缓冲的记录由 `drop` 计数。流错误包括 EPIPE，首次发生即禁用输出，无需向坏管道再写诊断。

`log.health()` 返回进程内快照。包含失效、背压、关闭状态，及 `streamErrors`、`writeErrors`、`saturations`、`droppedBackpressure`、`droppedBuffer`、`droppedUnavailable`、`shutdownTimeouts`。失效或超时后无法精确统计已缓冲或部分写入的损失。`log.shutdown()` 停止接收，等待异步排空及关闭最多 250 ms，超时请求清理。关闭同步退出刷新，保留 fd 2；已经发出的系统写可能超过等待期限。CLI 和 daemon 只关闭自有 logger，注入者管理自己的实例。见 [Node 缓冲及计数](../../local/logging.mjs#L66-L153)、[退出](../../local/logging.mjs#L179-L208)、[CLI](../../local/cli.mjs#L8-L25)、[daemon](../../local/daemon.mjs#L104-L133)和 [Node 日志说明](../../local/LOGGING.md#L40-L68)。

## 宿主负责日志保留和轮转

应用默认只向 stderr 发日志。宿主或服务管理器负责收集、轮转、保留期限、磁盘配额及访问。重定向为文件时仍由宿主管理轮转。终端输出无法替代持久审计。Server 的 [Compose 配置](../../compose.yaml#L12-L16)静态声明 `json-file`、`max-size: "10m"`、`max-file: "3"`。Compose 运行未验证。Local 无仓库内采集配置。当前未增加远程日志出口。

## 历史证据保留各自的限制

| 范围 | 已有记录及本轮状态 |
| --- | --- |
| Server Round 4 | 历史记录为离线 Go race、真实 SQLite 和进程内 HTTP handler 通过。监听、双进程 HTTP、Docker、生产飞书和采集器轮转为 NOT RUN。本轮均未执行。见 [Server 日志说明](../../server/LOGGING.md#L28-L31)。 |
| Node Round 4 | 历史记录为变更 JavaScript 的语法已检查。投影与错误分类、SQLite 阶段和重放、异步 EPIPE、慢消费者、背压与丢弃、排空及超时、真实关闭管道和本地轮转为 NOT RUN。本轮均未执行。见 [Node 日志说明](../../local/LOGGING.md#L70-L75)。 |
| 历史环境阻塞 | 回环监听曾被环境以 EPERM 拒绝。日志子进程用例也曾在 `spawnSync node` 处因 EPERM 失败，子进程未启动，未形成异步 stderr 崩溃或正常退出的证据。该场景仍为 NOT RUN。本轮未重试。见[用例入口](../../local/logging.test.mjs#L111-L132)。 |

**已废弃判断。** Connie 基础设施选型原稿与修正稿曾记录「包清单尚未声明 Pino」「版本未锁定」「Node 自行构造 stderr 日志」。当前包清单、锁文件和 Node logger 已取代这些状态。标准库分工、固定字段、背压隔离、宿主轮转及测试边界仍适用，沿革见[来源矩阵](source-map.md)。

字段、原因、日志目标、依赖或收集责任变化时，变更作者同步本页与两端日志说明。独立评审者核对敏感字段及验证状态。

## 受管启动的日志文件

`connie up` 为 Server 和 Daemon 分别使用私有日志文件，大小阈值为 1 MiB 并保留一代。`connie logs` 仅展示允许字段，支持按组件、行数和跟随读取。见[本机冷启动和发布](cold-start.md)。

真实宿主探测保留路径、可解析的版本、固定状态与原因。子进程原始 stderr 不进入 Connie 日志。终端输出仅供当前用户查看，投递与执行证据保存在本地协作库。

Go 开发候选的 `connie logs` 在快照和文本跟随模式中逐条输出相同的诊断字段。有值且通过校验的时间、级别、组件、事件、操作、阶段、结果、原因、耗时和关联字段均可显示。关联字段限现有格式的 `task_id_hash`、`message_id_hash` 和正安全整数 `event_seq`。

## 自主协作日志

Server 使用协作请求日志记录自主登记、目录核准、认领、收件和报告的操作类别、状态与关联摘要。成员名称、登记密钥与摘要、绑定文件正文以及 Worker 凭据属于私有接口和状态。用户投影仅提供公开显示名称、模式和最近 CLI 交互时间。

## Stage B Go Daemon

Go Daemon 使用现有受管日志轮转和固定事件字段。出站确认与退避写入本地事务记录，关联诊断使用摘要。原生 stderr 单独排空。见 [Stage B 运行说明](go-stage-b.md)。
