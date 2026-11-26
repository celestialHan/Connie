---
name: collab
description: Use Connie local collaboration commands to attach, route work, report progress, and review Worker spawn approvals.
---

Use `--json` when consuming CLI output programmatically. An accepted operation may still be queued.

- Users use `login`, `status`, `daemon start|stop|status`, `skill install`, and `approvals list|approve|reject`. Review the full spawn binding before deciding. Pass the reviewed `--binding-hash` explicitly. Use `status --worker ID --intervene` for manual intervention.
- Workers use `collab start --goal`, `attach --space`, `detach`, `report progress|result|blocked`, `artifact add`, `ask-router`, and `context --watch`. After an attach or wake failure, preserve the returned space and request IDs and retry `attach --space ID` in the same verified session.
- Routers use `workers list`, `collab log`, `artifacts list`, `dispatch`, `steer`, `cancel`, `decision request`, `collab finish`, and `worker spawn`. Spawn requests await user approval.

Use the credential injected for your role. Keep credentials out of output, logs, prompts, and artifacts. Leave private sessions and credential files untouched. A 403 ends the attempted operation. This skill grants no permissions.
