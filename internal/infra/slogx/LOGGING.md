# Connie logs

The default logger emits one JSON object per line to stderr using Go's `log/slog`. Supply `Options.Logger` to inject a logger. Every record includes `component="server"` and the stable event name in both `event` and `msg`. INFO records accepted work and lifecycle events, WARN records request rejections and unconfirmed deliveries, and ERROR records service failures.

| Path | Event checklist |
| --- | --- |
| Lifecycle and SQLite | `server.starting`, `server.ready`, `server.restarted`, `server.closed`, `server.start_failed`, `sqlite.ready`, `sqlite.transaction_failed`, `sqlite.close_failed`, `http.listening`, `http.runtime_error`, `process.failed` |
| Message attachments | `message_attachment.cleanup_failed` is emitted at ERROR when a request does not retain the storage reference and deleting the staged file fails. Logs omit the path and raw error. |
| Rejections | `http.rejected` and `health.rejected` record a fixed reason and HTTP status. |
| Collaboration requests | Display-name validation failures during Router or Worker rename or cooperative registration emit `collab.request` at WARN with `stage=transaction`, `result=rejected`, `reason=invalid_display_name`, and `http_status=400`. Logs omit the submitted name and credentials. |
| Workbench authorization | `collab.request` keeps the actual HTTP status. A 401 or 403 records WARN `rejected` with `unauthorized` or `outside_scope`. A 503 from the login or approval service records ERROR `failed` with `unavailable`. Session data and approval payloads stay out of logs. |
| Daemon WebSocket | Server uses `collab.request` with `operation=connect`, `stage=upgrade\|disconnect` and `daemon_id_hash`. Accepted upgrades and disconnects use HTTP status `101`. Daemon uses `daemon.presence_stopped` with reason `denied\|daemon_replaced\|credential_expired`. Logs omit raw credentials, handshake headers, URLs, and client addresses. |
| Worker command approval notice | Server records the attempt to put the private approval reference into the Router inbox as `collab.request` with `operation=worker_command_approval_notice`. |
| Inbox access | Server records `collab.request` with `operation=router_inbox` or `operation=worker_inbox` for list, detail and acknowledgement requests. |
| Worker inbox reminders | Daemon emits `cooperative.inbox_unavailable` when it cannot complete an inbox scan or start a reminder. It emits `cooperative.delivery_unconfirmed` when the native command started and its outcome is uncertain. Both are WARN events available in `connie logs`. The inbox remains readable. Logs omit message text, credentials, paths and raw errors. |
| Feishu verification | `feishu.accepted` and `feishu.rejected`, including `signature_invalid`, `signature_stale`, `token_mismatch`, and `nonce_replay`. |

## IM

IM adapters use the Server logger. A managed Server writes these JSON lines to `$CONNIE_HOME/logs/server.log` with `component="server"` and the channel identifier in `provider`. Use `connie logs --component server --follow` to read the filtered stream. Startup failures use fixed reasons such as `config_read`, `lock_unavailable`, or `journal_unavailable`.

| Path | Events |
| --- | --- |
| Lifecycle | `im.start_failed`, `im.connected`, `im.reconnecting`, `im.reconnected`, `im.connection_lost` |
| Inbox and submission | `im.inbox_failed`, `im.message_accepted`, `im.message_submitted`, `im.submit_rejected`, `im.work_retry` |
| Replies and reactions | `im.reply_failed`, `im.reply_unconfirmed`, `im.reply_posted`, `im.reaction_failed` |

IM events correlate the original channel message with `message_id_hash` and may include `connie_message_id_hash`, `reply_id_hash`, or `reply_message_id_hash`. Failure diagnostics use fixed reasons and an HTTP status in the range 100–599 when available. The fields `stage` and `result` identify work the adapter will retry. The Feishu adapter emits these events with `provider="feishu"` and suppresses SDK runtime tracing.

## Correlation and privacy

The linkage keys are `task_id_hash`, `message_id_hash`, `executor_id_hash`,
`agent_id_hash`, and `threadId_hash`. The components use
`"sha256:" + lowercase_hex(SHA256(raw_UTF8_bytes))` for nonempty valid Unicode
IDs of at most 1024 UTF-8 bytes. Inputs are used without normalization.
Match the same hash key across components.

Use opaque identifiers. Payload text, raw credentials, file data, raw errors, content and artifact digests, and local paths stay out of the log.

Server retains `log/slog` and `net/http`. The runtime handles stderr
collection and retention. The Server compose settings apply to the Server
container. Local host stderr rotation is configured independently.

受管冷启动将结构化 Server 日志写入 `CONNIE_HOME/logs/server.log`，并保留一代约 1 MiB 的轮转日志。直接启动入口仍默认写入标准错误。

Go `connie logs` 在快照和跟随模式下使用同一字段白名单。符合既有摘要格式的 `task_id_hash`、`message_id_hash` 和有效 `event_seq` 可用于关联诊断。IM 事件还支持上述渠道、回复摘要和 HTTP 状态。
