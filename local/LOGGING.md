# Local daemon logs

The CLI and local daemon use Pino 10.4.0 with an async SonicBoom 4.2.1
destination on fd 2. Each JSON line includes `component` set to `local` and an ISO 8601 UTC
timestamp in `time`, alongside `level` and `event`. Tests can inject a writer
through `createLogger(write)`.

- Follow a task by `task_id_hash`, then use `message_id_hash` and `event_seq` to
  match a send with its acknowledgment. Logs include only positive safe
  integers for `event_seq`. Sync watermarks retain their protocol semantics.
- The fingerprint formula is `"sha256:" + lowercaseHex(SHA256(rawUTF8(id)))`,
  using the original UTF-8 bytes with no normalization. The six linkage fields are
  `task_id_hash`, `message_id_hash`, `executor_id_hash`, `agent_id_hash`,
  `threadId_hash`, and `turnId_hash`. Fields are omitted for missing, empty,
  malformed, or over-1024-byte IDs. An `ingest_rejected` record with reason
  `oversized_id` can still carry other IDs.
- Trace startup with `cli_startup`, `poll_started`, and `poll_received`. Trace
  ingestion with `dispatch_persisted`, `dispatch_replayed`, and `ingest_rejected`.
- Trace execution with `start_claimed`, `status_running`, `result_persisted`,
  `outbox_send`, and `event_acknowledged`. Check `outbox_retry`, `sync_conflict`,
  and `restart_unknown_no_auto_start` when delivery or execution is uncertain.
- For cancellation, check `result_start_revoked` before start, and
  `interrupt_requested`, `interrupt_returned`, `cancel_terminal`, or
  `interrupt_terminal_race` after claim. Interrupt return alone is not terminal evidence.
- For artifact failures, check `artifact_input_rejected`, `artifact_output_rejected`,
  or `artifact_publish_rejected`. Reasons include `hash_mismatch`, `size_mismatch`,
  `size_limit`, `unsafe_path`, and `quota_exceeded`.
- `info` covers normal milestones, `warn` covers recoverable failures and
  unknown execution, and `error` covers fatal operations and failed CLI exits.
  Errors emit fixed reasons and, when available, a numeric HTTP status.
- Keep raw errors, request or response bodies, URLs, headers, credentials,
  signing material, cards, instructions, inputs, paths, and file bytes out of
  log fields. Add tests with synthetic secrets when adding an error path.
- SQLite emits `sqlite_stage_ok` or `sqlite_stage_failed` after the actual
  `open`, `begin`, `commit`, `rollback`, or `close` operation. Failed stages
  carry a fixed reason such as `sqlite_commit_failed`. Open includes database
  initialization. Failed commit suppresses post-commit business logs, and
  rollback failure preserves the original error.

## Buffer and shutdown

The destination has a 32 KiB `maxLength` for pending log bytes, with
`minLength: 0` and no transport worker. On `write(false)` the logger sheds
INFO until `drain`. WARN and ERROR can use the remaining SonicBoom capacity.
SonicBoom emits `drop` for records that exceed the cap. An injected Writable
pauses all levels after `write(false)`. The logger keeps no additional queue.

`log.health()` returns a snapshot independent of stderr. `saturations`
counts entries into backpressure. `droppedBackpressure`, `droppedBuffer`,
and `droppedUnavailable` count rejected records at each boundary. A stream
error disables output and increments `streamErrors` once, including EPIPE
observed on the stream even when Pino disables its public write methods.
`writeErrors` counts synchronous destination exceptions.
Buffered or partially written records lost after a failure or timeout
cannot be counted exactly. Counters are process-local.

`log.shutdown()` stops intake and waits up to 250 ms for async drain and
close, then requests teardown and increments `shutdownTimeouts`. An OS write
already in flight may outlast that promise. The destination leaves fd 2 open.
The CLI and daemon shut down only their own loggers. Callers own any logger
they inject. Shutdown uses SonicBoom's `end` and `close`; the pinned
implementation's synchronous exit flush is disabled, and late callbacks
are guarded after forced teardown.

Local stderr collection, disk quotas, rotation, retention and access
permissions belong to the host or service manager. No Local collector
configuration is included. The Server compose rotation policy covers Server
container logs.

| Round 4 check | Status |
| --- | --- |
| Changed JavaScript syntax | Checked with `node --check` |
| JS projection and error classification, SQLite stages, reopen and replay | NOT RUN |
| Spawned EPIPE fixture, async Writable error, slow consumer, saturation/drop, drain and shutdown deadline | NOT RUN |
| Real closed stderr pipe, local rotation and sustained production load | NOT RUN |

These sanitized examples use synthetic IDs `task-1` and `message-1`.

```jsonl
{"level":"info","event":"cli_startup","component":"local","time":"2026-11-23T00:00:00.000Z"}
{"level":"info","event":"status_running","component":"local","time":"2026-11-23T00:00:01.000Z","task_id_hash":"sha256:7afaa346b4bf92bf9dc21e9ae809887412a86beb766842e99df7fee6573a4781","event_seq":2}
{"level":"warn","event":"sync_conflict","component":"local","time":"2026-11-23T00:00:02.000Z","task_id_hash":"sha256:7afaa346b4bf92bf9dc21e9ae809887412a86beb766842e99df7fee6573a4781","message_id_hash":"sha256:9deb880b43bdf6f465a0afb130aed71b31cf219626f3637f577d4167cd80e5f2","event_seq":2,"http_status":409,"reason":"conflict"}
{"level":"error","event":"cli_error","component":"local","time":"2026-11-23T00:00:03.000Z","http_status":403,"reason":"fatal"}
{"level":"error","event":"sqlite_stage_failed","component":"local","time":"2026-11-23T00:00:04.000Z","phase":"commit","reason":"sqlite_commit_failed"}
```

受管协作 Daemon 将分类后的 JSON 事件写入 `CONNIE_HOME/logs/daemon.log`，并保留一代约 1 MiB 的轮转日志。`connie logs` 从两个组件读取并按允许字段展示。

受管真实宿主丢弃原生子进程 stderr。探测输出仅保留版本与枚举原因，业务证据进入本地协作库。Worker 终端的模型消息经过控制字符过滤后显示。

Go 开发候选读取过渡 Node Daemon 的私有日志时，快照和文本跟随模式共用 Go 诊断字段白名单。
