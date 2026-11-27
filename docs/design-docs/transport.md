# Connie F1 mock HTTP transport

Frozen for the independent B Server and C local implementations. [F1 公共协议](contract-notes.md) governs decoding, authorization, replay, evidence and limits. Use canonical envelopes from [v1.schema.json](../../contracts/v1.schema.json). The HTTP wrappers, inspection fields and config below are transport data.

## Startup and config

Run from the draft root. Each process owns its SQLite database and artifact directory. Create directories as needed and preserve them across restarts.

```sh
GOPROXY=off GOTOOLCHAIN=local GOCACHE=/workspace/connie/draft/.gocache \
  go run ./server/cmd/connie-server --listen 127.0.0.1:8080 --db ./server.sqlite --artifacts ./server-artifacts --config ./mock.json
node local/cli.mjs daemon --server http://127.0.0.1:8080 --db ./local.sqlite --artifacts ./local-artifacts --executor-id pc-1 --agent-id codex-1 --token local-test --adapter fake --once
```

Exact server config example:

```json
{
  "mock": true,
  "fixture_bearer": "ingress-test",
  "executors": [
    {"executor_id": "pc-1", "bearer": "local-test", "agent_ids": ["codex-1"]}
  ],
  "mock_sources": [
    {
      "message_ref": "im:original-1",
      "initiator": "user-1",
      "authorization_ref": "auth-1",
      "target": {"executor_id": "pc-1", "agent_id": "codex-1", "mode": "create_managed"},
      "content_hash": "b94de3444b4eb3e8352940ec922aea75c58a297921e38dc38fb1a9538f271b1c",
      "reply_ref": "im:reply-to-original-1",
      "confirmation_required": true,
      "allow_cancel": true,
      "reply_outcome": "sent"
    }
  ],
  "confirmation_ttl_seconds": 600,
  "artifact_media_types": ["text/plain", "text/markdown", "application/json"],
  "input_seeds": []
}
```

All keys shown are required except `confirmation_ttl_seconds` (default 600, integer 1–1800) and `input_seeds` (default []). Input seed entries are exactly `{"artifact_id":"id","type":"text/plain","bytes_base64":"YWJj"}` with standard padded base64. Reject unknown keys, invalid values, duplicate executor IDs, agent IDs within an executor, bearer values, message refs or seed IDs, and source targets outside the registry. Bearers are nonempty ASCII HTTP bearer tokens. Mock source entries are server-only verified fixture records. They bind the original message, registered initiator, original authorization, target, content hash and reply location. A record authorizes exactly that content, with an additional fixture confirmation gate when configured. `reply_outcome` is `sent` or `unknown`. When `mock` is false both fixture routes return 404, mock sources are inactive, and the mock Router and sender cannot run. F1 has no sourced real Feishu signature implementation and accepts no real Feishu events or callbacks.

The example accepts the `msg-dispatch-2` envelope from `tests/fixtures/contracts/messages.json`. Fetch the task view after dispatch and use its persisted expiry and binding hash when constructing the confirmation callback. The canonical confirmation fixture has a fixed expiry for hash tests.

## Requests and acknowledgements

Use `Authorization: Bearer TOKEN`. The fixture bearer works only on fixture routes. An executor bearer identifies one executor, and poll checks agent membership. For remaining executor routes derive the agent and executor from the persisted task and verify registration and ownership on every request. JSON requests use `Content-Type: application/json` (UTF-8, optional `charset=utf-8`), one JSON value, and identity encoding. JSON replies use `application/json`, and all responses use `Cache-Control: no-store`. Apply 1 MiB per envelope and 1 KiB per ID/ref in UTF-8. Encode each path ID as a single percent-encoded UTF-8 segment, using %2E for dot-only segments. Split the escaped path first, decode each segment once and match the resulting string exactly. Use storage keys independent of user paths.

| Request | Success |
| --- | --- |
| `GET /healthz` | Public. 200 `{"ok":true}` once config, DB and artifacts are ready, otherwise 503. |
| `POST /fixture/feishu` | Fixture bearer. Accept exactly one dispatch, confirmation or cancel_request. 200 returns the task view below, after durable commit, including for identical replays. |
| `GET /fixture/tasks/{id}` | Fixture bearer. 200 returns the task view below for a persisted task. |
| `GET /v1/poll?executor_id=ID&agent_id=ID` | Executor bearer, both query fields required exactly once. 200 `{"messages":[]}` or that wrapper with canonical pending dispatch/cancel envelopes. |
| `POST /v1/events` | Executor bearer. One status, result or sync envelope. 200 `{"last_event_seq":N}` after commit. |
| `POST /v1/artifacts/manifest` | Executor bearer. One artifact_manifest. 204 after persisting the manifest. |
| `PUT /v1/artifacts/{task_id}/{artifact_id}` | Executor bearer. Raw bytes with `Content-Type: application/octet-stream`. 204 after verification and durable publication. |
| `GET /v1/artifacts/{task_id}/{artifact_id}` | Executor bearer. 200 with verified raw bytes, persisted media type and exact Content-Length. |

204 has an empty body. Errors use `{"code":"...","message":"..."}`. Use 400 `invalid_request` for malformed/schema-invalid JSON, wrong envelope type or invalid query/path, and 400 `unsupported_version` for another lexical integer version. Use 401 `unauthorized` for missing/wrong bearer, 403 `unauthorized` for wrong ownership or mismatched verified source, 404 `not_found` for missing routes/tasks/unpublished artifact reads, 405 `method_not_allowed` for wrong methods on enabled routes, 409 `hash_conflict` for immutable hash conflicts, 409 `conflict` for inconsistent replays, sequence gaps or invalid transitions, 409 `not_ready` for missing prerequisites, 410 `expired` for expired pending confirmation, 413 `too_large` for byte limits, 415 `unsupported_media_type` for HTTP or manifest media type rejection, and 422 `invalid_hash` for hash or byte length mismatches. Use 503 `unavailable` for transient storage failures or unready health. On ambiguous transport failure, retry the same persisted operation. A 2xx ack means only what the route specifies.

## Mock ingress, Router and delivery

- The fake Router is a server-side pass-through identified as `mock`. It verifies the source record and preserves the original target and dispatch envelope. It never runs a model or rewrites scope. Before persisting dispatch, recompute the hash and check all input IDs and hashes against seeds, claim their verified bytes for the task and enforce the combined byte budget. A source ref is bound to its first task ID. Persist immutable source, authorization, target, hash, reply position and dispatch together. Replays return the saved view.
- For a gated dispatch, atomically persist the pending binding and compute expiry from the Server's persistence time. A callback must match the verified source tuple and persisted task/hash/target, expiry and binding hash exactly. Atomically record approve and enable dispatch, or record deny and close the task. An already committed identical callback returns current state even after expiry. A different decision conflicts. Late unconsumed callbacks return 410. Inspection reports expired when a pending binding reaches expiry. Approval never overrides a cancellation.
- Cancel has no source fields in the envelope. Resolve the saved task's original verified source record, require `allow_cancel` and exact task hash and original target, then save the first cancel envelope and latch the request. Subsequent valid requests return the saved view and preserve the first envelope. If dispatch was never eligible, close the gate and do not offer either envelope. Otherwise offer dispatch first if still unacknowledged, then cancel, including both in the same poll when applicable. Result evidence determines the execution outcome.
- Poll is non-destructive. Return pending envelopes ordered by task ID in UTF-8 byte order, dispatch before cancel for each task. Return the longest ordered prefix fitting 1 MiB including the wrapper, with a single envelope allowed to exceed that aggregate cap by wrapper overhead only. Stop offering dispatch after the first committed status/result. Stop offering cancel after an evidenced terminal status/result. Local ingests the full poll batch durably before attempting starts.
- The task view is exactly `{"dispatch":ENVELOPE,"confirmation":{"state":"none","expires_at":null,"binding_hash":null},"cancel_requested":false,"execution_state":null,"last_event_seq":0,"result":null,"reply":{"state":"none","reply_ref":"im:reply-to-original-1","result_ref":null}}`. Confirmation state is `none|pending|approve|deny|expired`, with Unix milliseconds and the binding hash populated for any gated task. Execution state is null until a status/result commits. Result is the canonical envelope or null. Reply state is `none|sent|unknown`. On the first committed result, the mock sender persists its configured outcome and the result's idempotency key as `result_ref` in the same transaction, with no external send. Replays preserve the reply record. Unknown is never automatically resent.

## Local, events and artifacts

- Local validates dispatch and inputs before startup, persists an accepted event and a start claim before calling the adapter, and serializes by actual thread. Download and verify all referenced inputs before start. A known unstarted accepted task may proceed only from its original durable eligibility. After an ambiguous start or restart, reconcile existing evidence or report unknown without automatic start. Replayed dispatch and sync never grant new execution eligibility. Process cancellation in the same batch before starting.
- The fake adapter uses explicit `--adapter fake`. Optional environment variable `CONNIE_FAKE_OUTCOME` is `succeeded` (default), `failed`, `unknown`, or `hold`. Reject other values. It preserves bind_existing's thread ID, allocates `fake-thread:<task_id>` for create_managed and `fake-turn:<task_id>` for a known start. Persist fake start/terminal evidence so hold turns can reconcile and interrupt across daemon restarts. Success/failure emits running then one result with summary `fake succeeded` or `fake failed`, no artifacts, and `turn_failed` on failure. Unknown simulates an ambiguous start and emits unknown without a turn ID or result. Hold emits running and returns to polling. An interrupt of a held turn yields matching `interrupted` evidence, and cancellation before start only yields `start_revoked` after atomic revocation. A committed terminal outcome wins over later cancellation. No model, shell execution or interpretation of instructions.
- Status/result outbox starts at seq 1 (accepted), increments by one, and preserves original envelopes on retry. Server accepts only the next sequence or a matching replay of a committed event. Compare decoded type/payload for business replay, including seq, and reject conflicting content. An ack returns the Server's current contiguous waterline for that task. Drop only outbox events covered by this ack. A sync consumes no sequence and acknowledges the same waterline. Require its claimed waterline at or below both the snapshot sequence and the actual server waterline. Verify any already-known result reference and mapping. If the referenced result could still be above the waterline, accept sync as a hint and request recovery by the returned waterline only. Local replays originals after the ack in order. Sync alone never applies terminal state. A terminal status may be followed by a matching result; subsequent conflicting terminal transitions or distinct results are rejected.
- For outputs post manifest first, PUT second, and wait for successful publication of every listed artifact before POSTing result. An artifact ID is unique within a task across inputs and outputs. Result with absent/unpublished IDs returns 409 `not_ready`. Inputs already published from seeds at dispatch can be read, and are immutable. Manifest replay requires identical metadata for that task/ID. PUT streams to temporary storage, enforces 32 MiB per artifact and 64 MiB per task including distinct verified inputs/outputs, then verifies actual size and SHA-256 before publication. Serialize quota and publication decisions per task so replays and races cannot double-count. Repeated identical PUT returns 204 after byte validation. Failed/interrupted writes cannot make a new artifact readable. Never interpret manifest `local_ref` as a server path. Local must constrain real artifact paths to its artifact directory and prevent symlink escapes.
- `--once` performs one poll and drains available local work and outbox for that cycle, then exits even if a fake turn is held. Transport failures leave durable retry work and exit nonzero for `--once`. Without `--once`, repeat after one second, resuming from durable state. The executor bearer is scoped to its registered agents. Keep the two databases and artifact roots independent.
