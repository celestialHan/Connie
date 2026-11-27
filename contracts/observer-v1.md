# Connie observer v1

The [response schema](observer-v1.schema.json) is independent of the frozen
task wire. [Synthetic examples](../tests/fixtures/observer/) illustrate the API.
The observer reads production-tagged SQLite tasks in the fixed production scope.

- `POST /observe/v1/session` accepts one JSON string property, `credential`.
  Success sets an opaque cookie and returns `{"authenticated":true}`.
- `GET /observe/v1/tasks` accepts `limit` (1–100, default 30), `cursor`, and
  exact `task_id`, `execution_state`, and `confirmation_state` filters.
  Repeat the same effective filters and limit on continuation. Ordering uses the
  original task ID bytes. Refresh by omitting the cursor.
- `GET /observe/v1/tasks/{task_id}` reads current data, or the immutable list
  summary when given `snapshot_id`. Current detail has null `snapshot_at`.
- `GET /observe/v1/tasks/{task_id}/events` accepts `limit` (1–200, default 100)
  and `cursor`. Coverage describes the persisted status/result projection through
  `watermark` across the whole snapshot, with null endpoints when empty.
  It reports gaps in that sequence interval and makes no assertion about other history.

Public task keys are domain-separated SHA-256 identifiers. Correlation hashes
use the existing log convention and serve a separate purpose. Confirmation
expiry is a persisted Unix millisecond value. Field status distinguishes
unconnected capabilities, absent records, and unrecognized stored states.
Source connectivity comes from the trusted integration flag. The current
production ingress remains disconnected.

## Current implementation lifecycle

The Go handler requires verified TLS for login and reads. Restart and effective
policy changes invalidate old cookies (401) and rotate the in-memory signing key.
After authentication and request-shape checks, unverifiable, unknown, unregistered
or evicted handles return 400 `invalid_cursor`, including old handles presented
after reauthentication. Handle-kind mismatch can fail verification with 400.
For a verifiable retained record, owner or scope mismatch returns 403 before
task, query, page size or record-kind mismatch returns 400. Historical detail
for a nonmember returns 404. A matching retired record returns 410
`cursor_expired` after those checks.

Snapshots expire after five minutes. Up to 32 retired records can remain in the
same process until at most ten minutes from snapshot creation, with earlier
eviction under capacity pressure. Clients can start a fresh read after either
cursor error.

The 2026-11-23 20:54 Asia/Shanghai revision supersedes the original v3
requirement of 410 for old handles after reauthentication following restart.
That original requirement was unfulfilled.
