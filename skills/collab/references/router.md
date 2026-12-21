# Router reference

## Project state

Use `connie space view` for task state and `connie workers list` for attachment, capabilities and Worker IDs. Use `connie collab log --after CURSOR --limit 12` for event history. Continue from the last event cursor.

- For `connie worker spawn`, choose an existing canonical absolute working directory within project scope. On `worker_ready`, `source_item_id` identifies the original request.
- Use `connie dispatch` with a Worker ID and instruction. A cooperative assignment stays in `waiting_for_claim` until claimed. Only a running controlled task supports `connie steer`.
- Resolve outstanding tasks and unknown project state before running `connie collab finish`.

## CLI

Inside a managed app-server Router turn, the local Daemon authorizes these commands for the current project. A standalone Router CLI uses `CONNIE_ROUTER_TOKEN` and `CONNIE_SERVER` plus `--space SPACE_ID` (or `CONNIE_SESSION` / `CONNIE_SPACE_ID`).

```sh
connie space view [--space SPACE_ID] --json
connie workers list [--space SPACE_ID] --json
connie collab log [--space SPACE_ID] [--after CURSOR] [--limit N] --json
connie inbox [--space SPACE_ID] [--after CURSOR | --item ITEM_ID | --ack ITEM_ID]
connie artifacts list [--space SPACE_ID] --json
connie worker spawn [--space SPACE_ID] --role ROLE --cwd ABS_DIR --tool codex --reason REASON [--request-id ID] --json
connie dispatch [--space SPACE_ID] --worker WORKER_ID --instruction TEXT [--request-id ID] --json
connie steer [--space SPACE_ID] --task TASK_ID --instruction TEXT [--request-id ID] --json
connie cancel [--space SPACE_ID] --task TASK_ID --reason TEXT [--request-id ID] --json
connie decision request [--space SPACE_ID] --question TEXT [--request-id ID] --json
connie send [--space SPACE_ID] --target user --text TEXT [--request-id ID] --json
connie send [--space SPACE_ID] --target WORKER_ID --text TEXT [--reply-to WORK_ID] [--request-id ID] --json
connie reply [--space SPACE_ID] --message ITEM_ID --text TEXT [--request-id ID] --json
connie collab finish [--space SPACE_ID] --summary TEXT [--request-id ID] --json
```

The Daemon supplies the project's scope for managed dispatch. Standalone dispatch requires `scope` in `CONNIE_SESSION`.

An HTTP `202` can mean queued. For writes that support `--request-id`, specify it on the first attempt. If the outcome is uncertain, reuse it with identical arguments in the same session.

## Message routing

Run `connie inbox` in cursor order. Fetch each `detail_required` entry with `--item` and its `data.work_id`, then repeat the unread command while `has_more` is true. Complete items are acknowledged after output. The default view lists unread items. Use `--after` for history. For `from=worker/WORKER_ID`, use the ID after the slash as the target.

```sh
connie inbox --space SPACE_ID --item ITEM_ID
connie send --space SPACE_ID --target WORKER_ID --reply-to ITEM_ID --text "Answer" --json
```

Sending to a Worker returns a `work_id`. Multiple messages can reference the same item. The CLI accepts either `--text TEXT` or one positional body.

For a legacy Worker question, use `connie reply --space SPACE_ID --message ITEM_ID --text "Answer" --json` once. Only the triggering PMO message gets automatic writeback. Reply separately to each additional PMO message using its own `message_id`. Background turns have no automatic writeback. To post an independent update in the project conversation, use `connie send --target user --text TEXT --request-id ID` without `--reply-to`. This returns a `message_id`. Use the `result_available` item's `work_id` as the request ID for its verified outcome. Reuse the ID and text if delivery is uncertain. A new update needs a new ID.
