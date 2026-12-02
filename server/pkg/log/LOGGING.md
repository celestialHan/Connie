# Connie logs

The default logger emits one JSON object per line to stderr using Go's `log/slog`. Supply `Options.Logger` to inject a logger. Every record includes `component="server"` and the stable event name in both `event` and `msg`. INFO records accepted work and lifecycle events, WARN records request rejections and unresolved replies, and ERROR records service failures.

| Path | Event checklist |
| --- | --- |
| Lifecycle and SQLite | `server.starting`, `server.ready`, `server.restarted`, `server.closed`, `server.start_failed`, `sqlite.ready`, `sqlite.transaction_failed`, `sqlite.close_failed`, `http.listening`, `http.runtime_error`, `process.failed` |
| Fixture and confirmation | `dispatch.accepted`, `confirmation.pending`, `confirmation.approve`, `confirmation.deny`, `confirmation.expired`, `cancel_request.accepted`, `task_view.accepted` |
| Executor | `poll.accepted`, `poll.message`, `status.accepted`, `result.accepted`, `sync.accepted`. A disconnected sync can report `execution_state=unknown`. An inconsistent snapshot produces `sync.rejected`. A revoked start appears on both accepted status and matching result with `evidence=start_revoked`. |
| Artifacts | `artifact_manifest.accepted`, `artifact_upload.accepted`, `artifact_download.accepted`, `artifact_download.failed`. An upload has `published=true` when it commits the storage reference and `published=false` when an existing verified copy is reused. |
| Original reply | `reply.sent`, `reply.unknown`, `reply.replay_suppressed`. The reply events describe the durable sender outcome. Replaying a committed result does not invoke the sender again. |
| Rejections | `<operation>.rejected` carries fixed `reason` and `http_status` values. Examples include `unauthorized`, `outside_scope`, `invalid_request`, `invalid_hash`, `hash_conflict`, `conflict`, and `expired`. Artifact reasons distinguish hash mismatch, size mismatch, size limit and task quota. |
| Daemon WebSocket | Server uses `collab.request` with `operation=connect`, `stage=upgrade\|disconnect` and `daemon_id_hash`. Accepted upgrades and disconnects use HTTP status `101`. Daemon uses `daemon.presence_stopped` with reason `denied\|daemon_replaced\|credential_expired`. Logs omit raw credentials, handshake headers, URLs, and client addresses. |
| Feishu verification | `feishu.accepted` and `feishu.rejected`, including `signature_invalid`, `signature_stale`, `token_mismatch`, and `nonce_replay`. |

## Feishu IM

The local bridge writes JSON lines with `component="feishu"` through `ManagedLog` to `$CONNIE_HOME/logs/feishu.log`. Use `connie logs --component feishu --follow` to read the filtered stream. After the process acquires its lock, startup failures are logged with fixed reasons such as `config_read`, `app_secret_unavailable`, or `space_unavailable`.

| Path | Events |
| --- | --- |
| Lifecycle | `feishu.start_failed`, `feishu.stopped`, `feishu.websocket_connected`, `feishu.websocket_reconnecting`, `feishu.websocket_reconnected`, `feishu.websocket_stopped` |
| Inbox and submission | `feishu.inbox_failed`, `feishu.message_accepted`, `feishu.message_submitted`, `feishu.submit_rejected`, `feishu.work_retry` |
| Replies and reactions | `feishu.reply_failed`, `feishu.reply_unconfirmed`, `feishu.reply_posted`, `feishu.reaction_failed` |

Feishu events correlate the original Feishu message with `message_id_hash` and may include `connie_message_id_hash`, `reply_id_hash`, or `reply_message_id_hash`. Failure diagnostics use fixed reasons and an HTTP status in the range 100–599 when available. The fields `stage` and `result` identify work the bridge will retry. The SDK's runtime tracing is suppressed.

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

Go `connie logs` 在快照和跟随模式下使用同一字段白名单。符合既有摘要格式的 `task_id_hash`、`message_id_hash` 和有效 `event_seq` 可用于关联诊断。飞书组件还支持上述回复摘要和 HTTP 状态。
