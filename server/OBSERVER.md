# Observer injection and storage

A trusted Go host can pass `Options.Observer` to `server.Open` or replace it with
`(*Server).SetObserverConfig`. Supply a SHA-256 digest of the independent
high-entropy observer credential, the exact HTTPS origin serialized by the
browser, and `ObserverProductionScope`. An absent configuration or missing
required field disables the API. The existing executable injects no observer
policy. Policy injection rejects fixture and executor credential digests.
Observer authentication uses its own cookie.

The host must serve Observer through a TLS connection recognized by Go
`net/http` as `r.TLS != nil`. Plain HTTP is rejected before login body reads and
during query authentication. Origin validation is a separate check. Forwarded
headers have no role in transport verification. With TLS termination upstream,
the connection to this Go handler must also use TLS under this implementation.

Only a trusted production integration may set `ProductionConnected`. The
current host leaves it false. The SQLite migration is transactional and
idempotent. It adds a constrained `source_kind` column and an index over
`(source_kind,id)`. Existing rows keep their state and receive `unknown`.
New fixture rows use `fixture`; a future production entry point must explicitly
write `production` in its creation transaction. Existing mock operations can
access `fixture` and legacy `unknown` rows and preserve their source tags.
Global ID and source-reference uniqueness still apply across partitions.
A conflicting fixture dispatch receives a generic conflict without production
state. Observer reads only `production` while the integration flag is set.

Credential failures have a process-wide limit of eight digest mismatches per
one-minute window. Session expiry is fixed at 15 minutes. The service retains
up to 64 sessions and replaces a presented session on successful re-login.
The fixed scope is checked on each read. Observer reads preserve persisted
confirmation state and expiry.

List and event snapshots expire five minutes after the first read. The service
admits up to four concurrent first reads and retained snapshots combined per
session, and 32 across the service. Current detail reads count toward the in-flight limits and can proceed
when retained snapshots fill the cache. The service retains up to 8 MiB of accounted projections, 4,096 rows
per snapshot and 2,048 live continuation handles, with at most 128 live
continuation handles per session. A replay of an issued continuation uses no
additional handle slot. Oversize state and capacity exhaustion return 503.
A first read reserves a slot before SQLite access and rechecks policy generation,
session validity, timeout and capacity before publication. In-flight projections
have a per-read byte budget. SQLite still shares the single connection with
business operations. Reads and response encoding/writes occur outside the policy
mutex. A response authorized and prepared before rotation may finish writing
after rotation.

Handles contain a 128-bit random nonce and a 128-bit HMAC tag. The tag binds
handle kind, origin and scope under a random key generated at each effective
policy change. The key and sessions live in memory. Expiry cleanup discards
projections and keeps ownership, query bindings and list membership for at most
32 retired snapshots, bounded by each snapshot's row and handle limits.
Retired metadata can remain until at most ten minutes from snapshot creation,
with earlier eviction under capacity pressure. After authentication and
request-shape gates, unverifiable, unknown, unregistered and evicted handles
return 400 `invalid_cursor`. For retained records, owner or scope mismatch
returns 403 before task, query or size mismatch returns 400. An incompatible
handle kind returns 400 at verification. Historical detail for a nonmember
returns 404 before expiry. A matching retired record returns 410
`cursor_expired`. Restart and effective policy changes invalidate old cookies
(401) and rotate the key. After reauthentication, old handles return 400.
Both cursor errors have a re-read path in the UI.

工作台的成员模式、显示名称及自主任务自报依据来自 `/v1/collab/workbench` 的用户投影。此协作 API 与 `/observe/v1` 分属不同的路由和认证策略。
