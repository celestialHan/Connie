# 日志只记录可关联的诊断事实

## 业务证据保存在任务记录中

日志帮助定位请求、队列、存储和执行阶段。授权、执行终态和 ACK 以持久记录为准。日志失败不得改变业务事务或执行结果，也不得重新触发任务。日志管道的 EPIPE 只影响诊断。网络写入结果不明时，按原幂等键补报同一持久操作。见[恢复](recovery.md)。

## 字段由项目选择并按事件解释

| 范围 | 现行字段和含义 |
| --- | --- |
| 两端基础字段 | `time`、`level`、`component`、`event`。Go 默认 JSON 还用同一个事件名作为 `msg`。 |
| 两端可选字段 | 下文六个关联摘要和 `event_seq`。失败时按调用点或固定分类输出 `reason` 与适用的数字 `http_status`。 |
| Go 按事件补充 | 受控状态与证据，如 `execution_state`、`evidence`、`last_event_seq`、`message_count`、`published` 和 `existing`。观察日志按独立事件记录。Go 调用点选择字段，`Server.log` 还接受调用方传来的属性。新增调用须审查属性和取值。 |

禁止写入请求或响应正文、原始 URL 和请求头、原始错误、凭据或签名材料、卡片和任务指令、文件字节及本机路径、内容摘要或制品摘要。使用不含敏感含义的标识。Go 自定义 logger 的输出策略由注入者负责。事件字段与固定原因见 [Go 日志实现](../../server/logging.go)。

| 阶段 | Go 事件和固定原因 |
| --- | --- |
| 启动和 SQLite | `server.starting`、`sqlite.ready`、`server.ready`、`server.restarted`、`http.listening`、`server.closed`。失败包括 `server.start_failed`、`sqlite.transaction_failed`、`sqlite.close_failed`、`process.failed` 和 `http.runtime_error`。事务原因有 `begin`、`commit`、`rollback`。 |
| 请求、授权和轮询 | `dispatch.accepted`、`confirmation.pending`、`confirmation.approve`、`confirmation.deny`、`confirmation.expired`、`cancel_request.accepted`、`task_view.accepted`、`poll.accepted` 和 `poll.message`。拒绝用 `<operation>.rejected`，原因如 `unauthorized`、`outside_scope`、`invalid_request`、`invalid_hash`、`hash_conflict`、`conflict` 和 `expired`。飞书验证有 `feishu.accepted`、`feishu.rejected`，原因如 `signature_invalid`、`signature_stale`、`token_mismatch` 和 `nonce_replay`。 |
| 执行、取消和回报 | `status.accepted`、`result.accepted`、`sync.accepted`、`sync.rejected`。首次回复和重放分别看 `reply.sent`、`reply.unknown`、`reply.replay_suppressed`。模拟 `reply.sent` 对应已保存的模拟回执。 |
| 制品 | `artifact_manifest.accepted`、`artifact_upload.accepted`、`artifact_download.accepted` 和 `artifact_download.failed`。失败原因含 `artifact_hash_mismatch`、`artifact_size_mismatch`、`artifact_size_limit`、`artifact_quota_exceeded`。上传的 `published` 区分新发布和重用已验证副本。 |

INFO 用于里程碑，WARN 用于拒绝、可恢复失败或未决状态，ERROR 用于服务或操作失败。锁定业务状态时，应先查事务与事件。SQLite 成功日志只在对应阶段成功后输出。阶段清单和使用示例见 [Server 日志说明](../../server/LOGGING.md)。

## 以相同的原字节关联两端日志

六个键为 `task_id_hash`、`message_id_hash`、`executor_id_hash`、`agent_id_hash`、`threadId_hash`、`turnId_hash`。计算方式是 `"sha256:" + lowercase_hex(SHA256(raw_UTF8_bytes))`。不去空白、不改大小写、不做 Unicode 归一化。无值、空值、非法 Unicode 或超过 1024 UTF-8 字节的标识只省略该键。`event_seq` 只记录正安全整数。先按 `task_id_hash` 查同一任务，再用 `message_id_hash` 和 `event_seq` 核对发送与 ACK。日志摘要用于诊断关联。它不匿名化数据，也不能授予权限。协议中的 `content_hash` 和 `binding_hash` 有各自的校验语义。见 [Go 摘要](../../server/logging.go#L65-L78)和[协议](architecture.md#信封保留业务身份和执行目标)。

## Server 日志输出

默认 `log/slog` JSON Handler 向 stderr 写单行 JSON。`Options.Logger` 可注入 logger，业务调用带 `component=server`，事件名也作为 `msg`。当前未实现定制 EPIPE 处理、背压、健康计数或日志退出排空。默认 slog 调用不向业务返回 Handler 写错误，当前也没有据此报告日志健康的路径。见 [默认 logger](../../server/logging.go#L13-L16)、[注入入口](../../server/store.go#L40-L66)和[进程接线](../../server/internal/app/server.go#L22)。

## 宿主负责日志保留和轮转

应用默认只向 stderr 发日志。宿主或服务管理器负责收集、轮转、保留期限、磁盘配额及访问。重定向为文件时仍由宿主管理轮转。终端输出无法替代持久审计。Server 的 [Compose 配置](../../compose.yaml#L12-L16)静态声明 `json-file`、`max-size: "10m"`、`max-file: "3"`。Compose 运行未验证。Local 无仓库内采集配置。当前未增加远程日志出口。

## 受管启动的日志文件

`connie up` 为 Server 和 Daemon 分别使用私有日志文件，大小阈值为 1 MiB 并保留一代。`connie logs` 仅展示允许字段，支持按组件、行数和跟随读取。见[本机冷启动和发布](architecture.md#受管本机部署)。

真实宿主探测保留路径、可解析的版本、固定状态与原因。子进程原始 stderr 不进入 Connie 日志。终端输出仅供当前用户查看，投递与执行证据保存在本地协作库。

 `connie logs` 在快照和文本跟随模式中逐条输出相同的诊断字段。有值且通过校验的时间、级别、组件、事件、操作、阶段、结果、原因、耗时和关联字段均可显示。关联字段限现有格式的 `task_id_hash`、`message_id_hash` 和正安全整数 `event_seq`。

## 自主协作日志

Server 使用协作请求日志记录自主登记、目录核准、认领、收件和报告的操作类别、状态与关联摘要。成员名称、登记密钥与摘要、绑定文件正文以及 Worker 凭据属于私有接口和状态。用户投影仅提供公开显示名称、模式和最近 CLI 交互时间。

## Go Daemon

Go Daemon 使用现有受管日志轮转和固定事件字段。出站确认与退避写入本地事务记录，关联诊断使用摘要。原生 stderr 单独排空。见 [Go 运行说明](architecture.md#go-单二进制运行说明)。
