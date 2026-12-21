# Instance administration

## Environment variables

- `CONNIE_HOME`: managed Connie state directory (default `~/.connie`).
- `CONNIE_SERVER`: Server origin URL (for example `http://127.0.0.1:8787`; defaults to the local managed instance origin when running).
- `CONNIE_SESSION_ID`: local cooperative session ID (`cs_*`). It provides a fallback for local Worker commands that accept `--session` and can identify the bound session for `connie send`. Note: `CONNIE_COLLAB_SESSION` is **not** used.
- `CONNIE_SESSION`: JSON role-session object (`space_id`, `worker_id`, `task_id`, `session_id`, `scope`, `evidence`, `seq`, `artifact_ids`) for direct role-token CLI calls.
- `CONNIE_SPACE_ID`, `CONNIE_TASK_ID`, `CONNIE_WORKER_ID`: fallback identifiers for direct role-token CLI calls when `--space` / `--task` or `CONNIE_SESSION` fields are omitted.
- `CONNIE_USER_TOKEN`, `CONNIE_ROUTER_TOKEN`, `CONNIE_WORKER_TOKEN`: role bearer tokens (`CONNIE_<ROLE>_TOKEN`) for direct HTTP CLI calls.
- `CONNIE_CODEX_BIN`: optional Codex CLI binary name (`codex`) or absolute path.

## Instance management and diagnostics

```sh
connie up [--port PORT] [--mock] [--no-open] [--foreground] [--force-skill] [--no-skill-sync] [--json]
connie stop [--component server|daemon|all] [--json]
connie status [--watch] [--worker WORKER_ID] [--json]
connie logs [--component all|server|daemon] [--tail N] [--follow] [--json]
connie doctor [--watch] [--json]
connie skill show [--reference router|worker|instance] [--json]
connie skill install [--force] [--json]
connie daemon start|stop|status [--json]
connie version [--json]
```

- `--force-skill` conflicts with `--no-skill-sync`.
- `connie status` returns exit code `6` when the managed instance is `stopped`.
- `connie doctor` validates `$CONNIE_HOME`, `data/`, SQLite health (`server.db`, `daemon.db`), and write probes; it does not check skill files.
- `connie status --worker ID` reports the local state of a managed Worker. Use `--watch` to follow changes.

## Skill installation

`connie up` (unless given `--no-skill-sync`) and `connie skill install` write the guide to `$CONNIE_HOME/skills/collab/SKILL.md` and `$CONNIE_HOME/router-home/skills/collab/SKILL.md` with mode `0600`. References remain in the binary. Exact copies of older bundled versions upgrade automatically. Only the user should choose to replace local edits with `up --force-skill` or `skill install --force`.

## User authentication and approvals

```sh
connie login [--json]
connie approvals list [--json]
connie approvals approve SPAWN_ID --binding-hash SHA256 [--request-id ID] [--json]
connie approvals reject SPAWN_ID --binding-hash SHA256 [--request-id ID] [--json]
```

The user manages launch and sandbox approvals in the authorized Workbench session. An existing policy may grant approval automatically. CLI approval is for independently deployed servers. Agents must never approve their own requests.

Review the full spawn binding (`space_id`, `role`, `cwd`, `tool`, `reason`, `expires_at`, `binding_hash`) before approving or rejecting, and pass `--binding-hash` explicitly.
