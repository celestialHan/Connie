# Worker reference

## Cooperative sessions

Join an existing running local Connie space from the current session:

```sh
connie attach --space SPACE_ID --name "Session name" [--cwd ABS_DIR] [--session cs_ID] [--request-id ID] --json
```

Or create a new space, attach in cooperative mode, and wake the Router:

```sh
connie collab start --project-name "Project name" --name "Session name" [--cwd ABS_DIR] [--session cs_ID] [--request-id ID] --json
```

Read `collaboration_instructions` in the attachment response or first inbox response when present. Save the returned `session_id` (`cs_*`). For `inbox`, `claim`, `context`, `report`, `artifact`, and `detach`, pass `--session CS_ID` or set `CONNIE_SESSION_ID`. `connie send` no longer accepts `--session`. It can resolve the bound session through `CONNIE_SESSION_ID` or the host environment. Use `--target` to specify the recipient.

`--cwd` defaults to the current working directory (an existing canonical absolute directory). Attaching alone does not claim or start any task. Task scope does not grant filesystem access: the host sandbox and its approval policy still apply to every command, including commands outside the writable workspace.

```sh
connie inbox --session CS_ID [--after CURSOR | --item ITEM_ID] --json
connie inbox --session CS_ID --ack ITEM_ID --json
connie claim TASK_ID --session CS_ID [--request-id ID] --json
connie context --session CS_ID [--watch] --json
connie send --target router --text "Message for the Router" [--reply-to WORK_ID] [--request-id ID] --json
connie report progress --task TASK_ID --session CS_ID [--seq N] --summary "Checking scope" [--request-id ID] --json
connie report blocked --task TASK_ID --session CS_ID [--seq N] --summary "Blocked reason" [--request-id ID] --json
connie report result --task TASK_ID --session CS_ID [--seq N] [--outcome succeeded|failed|cancelled] --summary "Findings" [--request-id ID] --json
connie artifact add FILE_PATH --session CS_ID [--request-id ID] --json
connie detach --session CS_ID --json
```

## Delivery and recovery

- An HTTP `202` can mean queued. For a retryable write such as `send`, supply `--request-id` on the first attempt and reuse it with identical arguments in the same session.
- Use `connie inbox` for tasks, messages, legacy replies and cancellations. Match `data.item_id` to an earlier `work_id`. Acknowledge each read item with `connie inbox --session CS_ID --ack ITEM_ID`.
- On a `cancel` notice for a claimed task, stop work and run `connie report result --task TASK_ID --session CS_ID --outcome cancelled --summary "Stopped on cancel" --json`.
- A `blocked` report keeps task ownership. The default result outcome is `succeeded`. For an unsuccessful task specify `--outcome failed`.
- If `claim` or `report` fails with an uncertain network error, retry the exact command in the same session so `binding.json` (`pending_claim` / `pending_report`) replays idempotently, and verify `last_seq` on reports.
- `connie artifact add` uploads a regular non-symlink file (`<= 32 MiB`, `<= 64 MiB` and `<= 256` artifacts per task) for the active claimed task and blocks Connie/Codex credential and binding paths.
- If `connie detach` returns `state="detaching"`, finish and report the active claimed task first.

## Controlled sessions

For a host-verified controlled session opened by the local Daemon (`connie session open --cwd ABS_DIR --tool codex --json`), local session CLI commands support:

```sh
connie collab start --mode controlled --session SESSION_ID --project-name "Project name" [--request-id ID] --json
connie attach --mode controlled --space SPACE_ID --session SESSION_ID [--request-id ID] --json
connie context --session SESSION_ID [--watch] --json
connie send --target router --text "Message" --json
connie detach --session SESSION_ID --json
```

Controlled task reports require native host evidence (background controlled Workers report via their native `report` dynamic tool). Direct role-token Worker CLI calls (`report`, `artifact add`, `send`, `context`, `detach`) require `CONNIE_WORKER_TOKEN` and `CONNIE_SERVER`, plus `CONNIE_SESSION` (or `CONNIE_SPACE_ID` / `CONNIE_TASK_ID` / `CONNIE_WORKER_ID`).
