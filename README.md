# Connie F1 mock deployment

`compose.yaml` runs the Go server as UID 65532 on an internal network with no
published host port. A test client attached to that network uses
`http://server:8080`. The read-only example config contains dummy fixture and
executor tokens. Real outbound delivery is disabled. The mock sender only
records the configured outcome in SQLite.

Keep the `sqlite` and `artifacts` named volumes across restarts. The container
root is read-only and `/tmp` is a writable tmpfs. The Dockerfile runs as
`65532:65532` and seeds the mount directories with that ownership. Existing or
restored volumes need to be writable by that UID and GID. Keep the SQLite
directory intact so SQLite can manage its companion files.

## Startup and restart diagnostics

Compose captures stdout and stderr through Docker's `json-file` driver. It
rotates at 10 MB and keeps up to three files per container. The application
writes structured JSON to stderr. Retention covers restarts of the same
container. Container replacement creates a new log stream, independent of the
persistent SQLite and artifact volumes.

For a future permitted deployment, inspect `docker compose logs --tail=100 server`.
Look for `server.starting`, `sqlite.ready`, `server.ready`, and `http.listening`.
On a restart with existing storage, look for `server.restarted` and check
`reply.replay_suppressed` if a committed result is replayed. For a startup
failure, check `server.start_failed` or `process.failed` and verify config
readability and volume ownership. An internal client can check `GET /healthz`
after startup. The component checklists and synthetic examples are indexed in
[ACCEPTANCE-ROUND2.md](ACCEPTANCE-ROUND2.md).

The deployment configuration was reviewed statically. Docker Compose validation,
image builds, container startup, rotation, and mounted volume permissions remain
unverified.

The Dockerfile needs a local vendor tree and locally available base images.
Prepare the vendor tree from the module cache at the draft root:

```sh
GOPROXY=off GOTOOLCHAIN=local GOCACHE=/workspace/connie/draft/.gocache go mod vendor
```

## Offline checks

Run `npm test` and `npm run test:go` from the draft root. The Node suite uses
explicit files and clears the loopback flag. The Go suite runs in readonly module
mode with the real SQLite driver. `integration/http-l1.mjs` is a blocked
placeholder for a future explicitly permitted two-process test and is outside
both suites.

## One controlled native task

`local/core-smoke.mjs` prepares a synthetic dispatch and fixture registry
under a private `RUN`. The fixed instruction is “Reply with the single word
CONNIE. Do not use tools or read files.” The bounded approval records the
2026-11-23 user delegation for the Connie MVP smoke and binds the exact
dispatch bytes. It applies only to this synthetic fixture.

The host inherits the installed CLI's ordinary environment and lets it resolve
its existing authentication. A dedicated Codex home and a new login are
unnecessary for private stdio. The permanent single-run claim is
`$RUN/run-claimed.json`. The child has separate pipes and an empty private
working directory. There is no TUI discovery, reconnect or restart.

The host checks the executable path and the tagged initialize response and
version. Initialization establishes the connection. Before sending
`turn/start`, the host requires a new `thread/start` reply with approval policy
`never`, sandbox type `readOnly`, network access false (including the schema
default), and the exact owned working directory. The turn inherits the checked
policy. Read-only can allow file reads and does not establish that tools or
external side effects are disabled. The instruction asks the model to refrain
from tools and reads. Observed item or tool activity outside the smoke scope
closes the connection and fails the smoke. Monitoring cannot undo side effects.

Run from the copied project's `draft` directory on the authorized host.
Prerequisites are the tagged Codex CLI with existing CLI authentication and
model access, Node with `node:sqlite` and the existing dependencies, a local
Go toolchain and cached modules, and permission to listen on loopback and to
start the private stdio child. Use one run, stop at the first error, and keep
the original sandbox and the permanent run claim.

```sh
cd /workspace/connie-pr-delivery-20261123.aqGjl7/draft
umask 077
set -o noclobber
ROOT=$(mktemp -d /tmp/connie-core.XXXXXXXX)
RUN="$ROOT/run"
GOPROXY=off GOTOOLCHAIN=local GOFLAGS=-mod=readonly GOCACHE="$ROOT/gocache" \
  go build -buildvcs=false -o "$ROOT/connie-server" ./server/cmd/connie-server
node local/core-smoke.mjs prepare "$RUN"
"$ROOT/connie-server" -listen 127.0.0.1:18765 \
  -db "$RUN/go.sqlite" -artifacts "$RUN/go-artifacts" -config "$RUN/server.json" \
  >"$ROOT/go.stdout" 2>"$ROOT/go.stderr" &
GO_PID=$!
trap 'kill "$GO_PID" 2>/dev/null; wait "$GO_PID" 2>/dev/null' EXIT
```

Wait for `http.listening`. Review the prepared dispatch and write the following
fields to `$RUN/approval.json` as a regular mode-0600 file. Use the digest
reported by prepare and an expiry within the next 180 seconds, in Unix
milliseconds.

```json
{
  "version": "0.171.0",
  "server": "http://127.0.0.1:18765",
  "binary": "/absolute/canonical/path/to/codex",
  "dispatch_sha256": "<prepared dispatch digest>",
  "delegation_ref": "2026-11-23 user-authorized Connie MVP synthetic smoke",
  "instruction": "Reply with the single word CONNIE. Do not use tools or read files.",
  "expires_at": 0,
  "model_use": "synthetic-smoke-one-new-turn"
}
```

```sh
timeout --signal=TERM --kill-after=20s 180s \
  node local/core-smoke.mjs run "$RUN" "$RUN/approval.json" \
  >"$ROOT/core.stdout" 2>"$ROOT/core.stderr"
```

Acceptance compares the exact captured final agent-message text with the native
fact, the durable local outbox result and the Go HTTP readback. It requires
`CONNIE` and the same thread, turn, result sequence and idempotency key. The
adapter bounds text to 4 KiB and matches early evidence against the returned
turn ID. A completed status without captured text remains unresolved.
Evidence output contains the match assertion and salted identifiers. The
result summary contains the actual text, so keep both SQLite databases
and the request/config files private. Native artifacts remain `not_connected`.

Go and Node use separate SQLite databases. The journal retains start claims
after ambiguous sends and treats interrupt acknowledgement separately from
terminal evidence. The test uses synthetic fixture ingress and source
registration with a real Codex model turn. This source change has not been
run against the authorized host.
