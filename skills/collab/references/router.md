# Router reference

## Tools and state

Use `space` for task state and `workers` for attachment, capabilities and `worker_id`. Check `log` when you need event history or result details.

- When `has_more` is true, pass `next_after` to `log` as a decimal string in `after`. On threads with a zero-argument `log`, use `connie collab log --after CURSOR --limit 12 --json`.
- For `data_omitted`, set `--after` to the event cursor minus one and `--limit 1`.
- For `spawn`, choose an existing canonical absolute `cwd` within project scope and use `tool="codex"`. On `worker_ready`, `source_item_id` identifies the original request if the reminder lacks context.
- `dispatch` takes a Worker ID and instruction. A cooperative assignment stays in `waiting_for_claim` until claimed. Only a running controlled task supports `steer`.
- `finish` retires the Router claim. Resolve all accepted, running and unknown tasks and any unknown space state first.

## CLI

Inside a managed app-server Router turn, the local Daemon authorizes these commands for the current project. A standalone Router CLI uses `CONNIE_ROUTER_TOKEN` and `CONNIE_SERVER` plus `--space SPACE_ID` (or `CONNIE_SESSION` / `CONNIE_SPACE_ID`).

```sh
connie space view [--space SPACE_ID] --json
connie workers list [--space SPACE_ID] --json
connie collab log [--space SPACE_ID] [--after CURSOR] [--limit N] --json
connie inbox [--space SPACE_ID] [--after CURSOR | --item ITEM_ID | --ack ITEM_ID] --json
connie artifacts list [--space SPACE_ID] --json
connie worker spawn [--space SPACE_ID] --role ROLE --cwd ABS_DIR --tool codex --reason REASON [--request-id ID] --json
connie dispatch [--space SPACE_ID] --worker WORKER_ID --instruction TEXT [--request-id ID] --json
connie steer [--space SPACE_ID] --task TASK_ID --instruction TEXT [--request-id ID] --json
connie cancel [--space SPACE_ID] --task TASK_ID --reason TEXT [--request-id ID] --json
connie decision request [--space SPACE_ID] --question TEXT [--request-id ID] --json
connie send [--space SPACE_ID] --target WORKER_ID --text TEXT [--reply-to WORK_ID] [--request-id ID] --json
connie reply [--space SPACE_ID] --message ITEM_ID --text TEXT [--request-id ID] --json
connie collab finish [--space SPACE_ID] --summary TEXT [--request-id ID] --json
```

CLI dispatch requires `scope` in `CONNIE_SESSION`. The native `dispatch` tool uses the project's scope.

An HTTP `202` can mean queued. For writes that support `--request-id`, specify it on the first attempt. If the outcome is uncertain, reuse it with identical arguments in the same session.

## Message routing

Use the reminder's `item` as `ITEM_ID` for reading, acknowledging and referencing a delivery. For `from=worker/WORKER_ID`, use the ID after the slash as the target.

```sh
connie inbox --space SPACE_ID --item ITEM_ID --json
connie inbox --space SPACE_ID --ack ITEM_ID --json
connie send --space SPACE_ID --target WORKER_ID --reply-to ITEM_ID --text "Answer" --json
```

`send` returns a `work_id`. Multiple messages can reference the same item. The CLI accepts either `--text TEXT` or one positional body.

For a legacy Worker question, use `connie reply --space SPACE_ID --message ITEM_ID --text "Answer" --json` once. The background Router's PMO user replies are automatic. Other turns, including task results and user decisions, do not automatically send messages to Workers or PMO.
