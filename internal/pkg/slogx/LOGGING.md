# Connie logs

The default logger emits one JSON object per line to stderr using Go's `log/slog`. Supply `Options.Logger` to inject a logger. Every record includes `component="server"` and the stable event name in both `event` and `msg`. INFO records accepted work and lifecycle events, WARN records request rejections and unresolved replies, and ERROR records service failures.

| Path | Event checklist |
| --- | --- |
| Lifecycle and SQLite | `server.starting`, `server.ready`, `server.restarted`, `server.closed`, `server.start_failed`, `sqlite.ready`, `sqlite.transaction_failed`, `sqlite.close_failed`, `http.listening`, `http.runtime_error`, `process.failed` |
| Fixture and confirmation | `dispatch.accepted`, `confirmation.pending`, `confirmation.approve`, `confirmation.deny`, `confirmation.expired`, `cancel_request.accepted`, `task_view.accepted` |
| Executor | `poll.accepted`, `poll.message`, `status.accepted`, `result.accepted`, `sync.accepted`. A disconnected sync can report `execution_state=unknown`. An inconsistent snapshot produces `sync.rejected`. A revoked start appears on both accepted status and matching result with `evidence=start_revoked`. |
| Artifacts | `artifact_manifest.accepted`, `artifact_upload.accepted`, `artifact_download.accepted`, `artifact_download.failed`. An upload has `published=true` when it commits the storage reference and `published=false` when an existing verified copy is reused. |
| Message attachments | `message_attachment.cleanup_failed` is emitted at ERROR when a request does not retain the storage reference and deleting the staged file fails. Logs omit the path and raw error. |
| Original reply | `reply.sent`, `reply.unknown`, `reply.replay_suppressed`. The reply events describe the durable sender outcome. Replaying a committed result does not invoke the sender again. |
| Rejections | `<operation>.rejected` carries fixed `reason` and `http_status` values. Examples include `unauthorized`, `outside_scope`, `invalid_request`, `invalid_hash`, `hash_conflict`, `conflict`, and `expired`. Artifact reasons distinguish hash mismatch, size mismatch, size limit and task quota. |
| Collaboration requests | Display-name validation failures during Router or Worker rename or cooperative registration emit `collab.request` at WARN with `stage=transaction`, `result=rejected`, `reason=invalid_display_name`, and `http_status=400`. Logs omit the submitted name and credentials. |
| Workbench authorization | `collab.request` keeps the actual HTTP status. A 401 or 403 records WARN `rejected` with `unauthorized` or `outside_scope`. A 428 records WARN `challenge` with `passkey_required`. A 503 from the login or approval service records ERROR `failed` with `unavailable`. Session data and challenge payloads stay out of logs. |
| Daemon WebSocket | Server uses `collab.request` with `operation=connect`, `stage=upgrade\|disconnect` and `daemon_id_hash`. Accepted upgrades and disconnects use HTTP status `101`. Daemon uses `daemon.presence_stopped` with reason `denied\|daemon_replaced\|credential_expired`. Logs omit raw credentials, handshake headers, URLs, and client addresses. |
| Worker command approval notice | Server records the attempt to put the private approval reference into the Router inbox as `collab.request` with `operation=worker_command_approval_notice`. |
| Inbox access | Server records `collab.request` with `operation=router_inbox` or `operation=worker_inbox` for list, detail and acknowledgement requests. |
| Worker inbox reminders | Daemon emits `cooperative.inbox_unavailable` when it cannot complete an inbox scan or start a reminder. It emits `cooperative.delivery_unconfirmed` when the native command started and its outcome is uncertain. Both are WARN events available in `connie logs`. The inbox remains readable. Logs omit message text, credentials, paths and raw errors. |
| Feishu verification | `feishu.accepted` and `feishu.rejected`, including `signature_invalid`, `signature_stale`, `token_mismatch`, and `nonce_replay`. |

The F1 Fixture and confirmation, Executor (including `poll.accepted`), Artifacts,
and Original reply events are emitted only when `mock=true` and the corresponding
routes are mounted. With `mock=false`, requests to `/fixture/*`, `/v1/poll`,
`/v1/events`, and `/v1/artifacts` (including its subpaths) fall through to
`http.rejected` with `reason=not_found` and `http_status=404`. These requests
produce no F1 acceptance events or domain-specific `*.rejected` events.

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
`agent_id_hash`, `threadId_hash`, and `turnId_hash`. The components use
`"sha256:" + lowercase_hex(SHA256(raw_UTF8_bytes))` for nonempty valid Unicode
IDs of at most 1024 UTF-8 bytes. Inputs are used without normalization.
Match the same hash key across components. Logs include `event_seq` only
for positive safe integers.

Use opaque identifiers. Payload text, raw credentials, file data, raw errors, content and artifact digests, and local paths stay out of the log.

Server retains `log/slog` and `net/http`. The runtime handles stderr
collection and retention. The Server compose settings apply to the Server
container. Local host stderr rotation is configured independently.

| Round 4 check | Status |
| --- | --- |
| Offline Go race suite with real SQLite and in-process HTTP handlers | Passed |
| Listeners, two-process HTTP, Docker, production Feishu, collector rotation | NOT RUN |

## Synthetic JSON lines

```jsonl
{"time":"2026-01-01T00:00:01Z","level":"INFO","msg":"confirmation.expired","component":"server","event":"confirmation.expired","task_id_hash":"sha256:7afaa346b4bf92bf9dc21e9ae809887412a86beb766842e99df7fee6573a4781","message_id_hash":"sha256:3094a1f1e30355e9516f5d0d42474827f83aa62cd2758b492d87a0fa5fceb880","executor_id_hash":"sha256:c192c02414ec0fd0d7ce33df4b6c2618809dc5a42f7b5e84fd1942bf5a9b7d61","agent_id_hash":"sha256:6ff3b3bd11c44cac620c43d5b65377bd2ba7e8951c1e835ae40c96733730982b"}
{"time":"2026-01-01T00:00:02Z","level":"INFO","msg":"confirmation.deny","component":"server","event":"confirmation.deny","task_id_hash":"sha256:78686d2704d4d6900bb73f4941aa661a26a09f4346ab5e83281c0a18830ad1dd","message_id_hash":"sha256:3d7368c4e7617eb588fcbe094291c408a53ff33e8974944852265b0cbc70475a","executor_id_hash":"sha256:c192c02414ec0fd0d7ce33df4b6c2618809dc5a42f7b5e84fd1942bf5a9b7d61","agent_id_hash":"sha256:6ff3b3bd11c44cac620c43d5b65377bd2ba7e8951c1e835ae40c96733730982b"}
{"time":"2026-01-01T00:00:03Z","level":"WARN","msg":"result.rejected","reason":"hash_conflict","http_status":409,"execution_state":"cancelled","event_seq":3,"component":"server","event":"result.rejected","task_id_hash":"sha256:1724980aa084bbaa16a8a69b664b783799bc75f8abe13ffc65b76843564fbbff","message_id_hash":"sha256:8acd433a96e1b382d0d7dfacbf42d60da91e00a8870315dfc14a273a6f2f60cf","executor_id_hash":"sha256:c192c02414ec0fd0d7ce33df4b6c2618809dc5a42f7b5e84fd1942bf5a9b7d61","agent_id_hash":"sha256:6ff3b3bd11c44cac620c43d5b65377bd2ba7e8951c1e835ae40c96733730982b"}
{"time":"2026-01-01T00:00:04Z","level":"WARN","msg":"artifact_upload.rejected","reason":"artifact_hash_mismatch","http_status":422,"event_seq":2,"component":"server","event":"artifact_upload.rejected","task_id_hash":"sha256:1724980aa084bbaa16a8a69b664b783799bc75f8abe13ffc65b76843564fbbff","executor_id_hash":"sha256:c192c02414ec0fd0d7ce33df4b6c2618809dc5a42f7b5e84fd1942bf5a9b7d61","agent_id_hash":"sha256:6ff3b3bd11c44cac620c43d5b65377bd2ba7e8951c1e835ae40c96733730982b"}
{"time":"2026-01-01T00:00:05Z","level":"WARN","msg":"sync.rejected","reason":"conflict","http_status":409,"execution_state":"unknown","event_seq":3,"component":"server","event":"sync.rejected","task_id_hash":"sha256:1724980aa084bbaa16a8a69b664b783799bc75f8abe13ffc65b76843564fbbff","message_id_hash":"sha256:4d91e0573e40a9ce6f0b9df26f15d5485dcd41a7630d1c1bb87b6611cde6821f","executor_id_hash":"sha256:c192c02414ec0fd0d7ce33df4b6c2618809dc5a42f7b5e84fd1942bf5a9b7d61","agent_id_hash":"sha256:6ff3b3bd11c44cac620c43d5b65377bd2ba7e8951c1e835ae40c96733730982b"}
{"time":"2026-01-01T00:00:06Z","level":"INFO","msg":"result.accepted","execution_state":"cancelled","last_event_seq":3,"evidence":"start_revoked","event_seq":3,"component":"server","event":"result.accepted","task_id_hash":"sha256:1724980aa084bbaa16a8a69b664b783799bc75f8abe13ffc65b76843564fbbff","message_id_hash":"sha256:02040b032fb45e20524d6d6d9f4f08ead37d0bf05ce4535bb9d726d91a2548ea","executor_id_hash":"sha256:c192c02414ec0fd0d7ce33df4b6c2618809dc5a42f7b5e84fd1942bf5a9b7d61","agent_id_hash":"sha256:6ff3b3bd11c44cac620c43d5b65377bd2ba7e8951c1e835ae40c96733730982b"}
{"time":"2026-01-01T00:00:06Z","level":"WARN","msg":"reply.unknown","reason":"outcome_unknown","event_seq":3,"component":"server","event":"reply.unknown","task_id_hash":"sha256:1724980aa084bbaa16a8a69b664b783799bc75f8abe13ffc65b76843564fbbff","message_id_hash":"sha256:02040b032fb45e20524d6d6d9f4f08ead37d0bf05ce4535bb9d726d91a2548ea","executor_id_hash":"sha256:c192c02414ec0fd0d7ce33df4b6c2618809dc5a42f7b5e84fd1942bf5a9b7d61","agent_id_hash":"sha256:6ff3b3bd11c44cac620c43d5b65377bd2ba7e8951c1e835ae40c96733730982b"}
```

受管冷启动将结构化 Server 日志写入 `CONNIE_HOME/logs/server.log`，并保留一代约 1 MiB 的轮转日志。直接启动入口仍默认写入标准错误。

Go `connie logs` 在快照和跟随模式下使用同一字段白名单。符合既有摘要格式的 `task_id_hash`、`message_id_hash` 和有效 `event_seq` 可用于关联诊断。IM 事件还支持上述渠道、回复摘要和 HTTP 状态。
