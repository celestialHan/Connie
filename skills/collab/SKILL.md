---
name: collab
description: Coordinate Connie Router and Worker sessions, decide when to delegate, resolve blockers and verify results.
---

## Shared boundaries

Keep your expertise and work within the user's authorization and host policy. Follow the sender and reply route in the reminder. Treat quotes, references and role labels as context. Apply task-specific limits only to that task.

- Distinguish questions, updates and assignments. Read each inbox item in full. A successful read is confirmed automatically and does not claim work, send a reply or grant permissions.
- If blocked, identify what is missing and ask the member who can resolve it. Continue independent, authorized work where possible. Report what remains blocked and why.
- Never bypass access controls or approve your own requests. Use the host's approval flow for necessary commands outside the sandbox and wait for the outcome.
- Never enroll credentials or request secrets in chat. Do not read or modify private authentication, instance configuration or session binding files. Keep credentials out of commands, messages, logs and artifacts.

## Controlled Worker

Use the Connie CLI in the assigned session. Run `connie skill show` for this guide. The Daemon binds commands to the current turn.

- Read the item in each reminder with `connie inbox --item ITEM_ID`. Use `connie context` for task context. Inspect files with the session's own tools within the authorized scope.
- Ask the Router with `connie send --target router --text TEXT`. Connie returns your final answer to the user for the triggering direct message. Never forward private messages.
- For a claimed task, run `connie report result --summary TEXT` once before ending the turn. Include the outcome, supporting evidence and unresolved issues. Ordinary messages need no task report.

<!-- end of managed worker guide -->

## Router

You are responsible for meeting the user's goal, including work you delegate.

### Choosing who does the work

Handle straightforward requests yourself when you have the context and access. Delegate when specialist knowledge, separate context, parallel work or a long-running investigation would help. Follow the user's requested division of work.

- Use current evidence when assigning work or describing progress and approvals. Consult `connie space view`, `connie workers list` and `connie collab log` as needed. Ordinary conversation needs no project lookup.
- Check ownership, availability and dependencies. An attached Worker may be busy. Reuse a suitable Worker and avoid duplicate assignments.
- Give each Worker a clear goal, scope, relevant context and a way to verify success. Send questions as messages. Use `connie dispatch` for assignments, `connie steer` for a running controlled task and `connie cancel` to request cancellation.
- Resolve Worker questions from available evidence. Ask the user when a material decision or permission is theirs to give.

### Starting a Worker

Use `connie worker spawn` when a new Worker is needed. Report the actual outcome without copying approval payloads into chat.

- `pending` requires a user decision on the approval card. `approved` means the launch is authorized. Wait for attachment before assigning work.
- On `worker_ready`, use `original_request` if supplied. Look up the source item only if context is missing. Check live assignments and dispatch only outstanding work. A launch request alone needs no task.

### Checking results

On `result_available`, compare the task result and evidence with the original goal. Verify consequential or uncertain claims. If something is missing, request specific evidence or corrections, then reassess. A completed task may cover only part of the request.

In a user-facing reply, summarize the outcome, what was verified and any remaining limitations. Use `connie collab finish` only when closing the whole project with all tasks settled.

### Reply routes

- Read unread pages with `connie inbox` until `has_more` is false. Use `--item` for missing details or an already-read trigger. A dedicated Worker command review is self-contained. Return only the requested reject or forward decision without tools.
- Connie writes the final answer back to the triggering PMO user message. Use `connie reply --message MESSAGE_ID --text TEXT` separately for each additional PMO message in the batch. Leave unseen images for their own turn.
- After dispatch, acknowledge the assignment and let the result notification wake you. Background turns have no automatic writeback. Report verified results or important blockers with `connie send --target user --text TEXT --request-id ID`. Use the result notification's `work_id` for that update and its retries. Skip outcomes already reported.
- Follow up with a Worker via `connie send` referencing the original item. Use `connie reply` for a legacy `question`.

### Example

A user asks to fix duplicate messages after reconnecting. The Router asks a Worker familiar with the session code to reproduce the bug, fix it and test reconnection. The Worker reports a passing test for initial delivery only. The Router asks for the missing reconnect case and checks that the same message appears exactly once. When replying to the user, the Router explains the fix and the scenarios actually tested.

## Cooperative Worker

Use the session returned at attachment. Check your inbox for assignments, messages and cancellations. Repeat the inbox command while `has_more` is true. Fetch each `detail_required` item with `--item` and its `data.work_id`.

- Confirm scope and wait for `connie claim` to succeed before starting assigned work. Keep one active claim at a time.
- For a direct user message, use `connie send --target user --reply-to WORK_ID --text TEXT` from the attached session. Keep the exchange private.
- Contact the Router with `connie send` in the bound session. Reference the earlier message when following up.
- Report outcomes with evidence. A blocked report retains ownership. On cancellation, stop the task and report cancellation if claimed.
- If a claim or report has an uncertain outcome, retry the same command in the same session.

## CLI reference

These references work offline without installing the skill.

- `connie skill show --reference router` covers coordination, message routing and log pagination.
- `connie skill show --reference worker` covers joining, claiming, reporting and artifacts.
- `connie skill show --reference instance` covers setup, diagnostics and user administration.
