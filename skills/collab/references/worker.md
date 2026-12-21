# Worker reference

## Controlled sessions

Only the Router can request a new controlled Worker. After approval, the Daemon launches the session in its authorized workspace. Use the CLI in the assigned session. The Daemon resolves your identity and current task. Do not attach or claim again. A report queues the summary for this turn. Connie records the outcome when execution stops.

```sh
connie inbox --item ITEM_ID
connie context
connie send --target router --text "Question"
connie report result --summary "Findings"
```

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
connie inbox --session CS_ID [--after CURSOR | --item ITEM_ID]
connie inbox --session CS_ID --ack ITEM_ID
connie claim TASK_ID --session CS_ID [--request-id ID] --json
connie context --session CS_ID [--watch] --json
connie send --target user --reply-to WORK_ID --text "Private reply" [--request-id ID] --json
connie send --target router --text "Message for the Router" [--reply-to WORK_ID] [--request-id ID] --json
connie report progress --task TASK_ID --session CS_ID [--seq N] --summary "Checking scope" [--request-id ID] --json
connie report blocked --task TASK_ID --session CS_ID [--seq N] --summary "Blocked reason" [--request-id ID] --json
connie report result --task TASK_ID --session CS_ID [--seq N] [--outcome succeeded|failed|cancelled] --summary "Findings" [--request-id ID] --json
connie artifact add FILE_PATH --session CS_ID [--request-id ID] --json
connie detach --session CS_ID --json
```

## Delivery and recovery

- An HTTP `202` can mean queued. For a retryable write such as `send`, supply `--request-id` on the first attempt and reuse it with identical arguments in the same session.
- Use `connie inbox` for tasks, messages, legacy replies and cancellations. Match `data.item_id` to an earlier `work_id`. The default view returns unread items. Complete items are acknowledged after output. Repeat while `has_more` is true and use `--item` with `data.work_id` for entries marked `detail_required`. Use `--after` for history.
- On a `cancel` notice for a claimed task, stop work and run `connie report result --task TASK_ID --session CS_ID --outcome cancelled --summary "Stopped on cancel" --json`.
- A `blocked` report keeps task ownership. The default result outcome is `succeeded`. For an unsuccessful task specify `--outcome failed`.
- If `claim` or `report` fails with an uncertain network error, retry the exact command in the same session so the Daemon can replay the pending request with its original ID, and verify `last_seq` on reports.
- `connie artifact add` uploads a regular non-symlink file (`<= 32 MiB`, `<= 64 MiB` and `<= 256` artifacts per task) for the active claimed task and blocks Connie/Codex credential and binding paths.
- If `connie detach` returns `state="detaching"`, finish and report the active claimed task first.

## Direct role credentials

Direct role-token Worker CLI calls (`report`, `artifact add`, `send`, `context`, `detach`) require `CONNIE_WORKER_TOKEN` and `CONNIE_SERVER`, plus `CONNIE_SESSION` (or `CONNIE_SPACE_ID` / `CONNIE_TASK_ID` / `CONNIE_WORKER_ID`).
