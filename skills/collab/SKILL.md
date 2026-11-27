---
name: collab
description: Join a Connie space from a current session, claim and report work, route messages, and review Worker spawn approvals.
---

Use `--json` when consuming CLI output programmatically. An accepted operation may still be queued.

## Join from the current session

When the user asks this session to join a running local Connie space, run:

```sh
connie attach --space SPACE_ID --name "Session name" --json
```

Save the returned `session_id`. Pass it explicitly to follow-up commands unless the host has set `CONNIE_COLLAB_SESSION` for this session. `--cwd DIRECTORY` sets the directory declared to Connie. Task execution still requires the existing space and Daemon directory grants. A join request alone gives no instruction to claim or execute a task.

```sh
connie inbox --session CS_ID --json
connie claim TASK_ID --session CS_ID --json
connie report progress --task TASK_ID --session CS_ID --summary "Checking scope"
connie ask-router "Question for the Router" --session CS_ID --json
connie report result --task TASK_ID --session CS_ID --outcome succeeded --summary "Findings"
connie detach --session CS_ID --json
```

Check the task scope and wait for successful claim before beginning work. Match replies in the inbox to the question ID. Acknowledge them with `connie inbox --session CS_ID --ack ITEM_ID`. Read cancellation messages and report `cancelled` after stopping your task. A blocked report retains responsibility. If a write times out, use the same session and repeat the same command with the same arguments. Check the result ACK. If detach returns `detaching`, finish and report the active task before confirming detach.

`context --session CS_ID --watch --json` is a bounded read of space context and inbox updates. Cooperative completion is self-reported. The host's input, native turns and forced interruption are outside the cooperative controls.

## Controlled sessions, Router, and user approvals

- Controlled Workers use the verified session provider and role credential for `collab start --goal`, `attach --space`, `report progress|result|blocked`, `artifact add`, `ask-router`, `context --watch`, and `detach`. Retry a failed attach or wake in the same verified session using the returned space and request IDs.
- Routers read `workers list` for modes and capabilities. Use `dispatch` to assign work. Cooperative dispatch waits for the member to claim it. Use `reply --message QUESTION_ID --text TEXT` for an inbox answer. Use native `steer` only with supported controlled Workers. `worker spawn` waits for user approval.
- Users use `status`, `approvals list|approve|reject`, and `status --worker ID --intervene` for manual intervention. Review the full spawn binding before deciding and pass the reviewed `--binding-hash` explicitly.

Keep credentials out of output, logs, prompts and artifacts. Leave `~/.codex/auth.json` and Connie binding files untouched. A 403 ends the attempted operation. This skill grants no permissions.

`connie up` syncs the managed template to `~/.codex/skills/connie-collab` and preserves local edits. The legacy `skill install` uses the Connie user directory. An already running desktop session may need to reload its skills.
