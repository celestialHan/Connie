# 本机执行与存储

- `daemon` 运行出站轮询、保活、重启对账与出站重试，并桥接自主协作会话。
- `host` 管理隔离目录、沙箱门禁、排他轮次与终态证据。`agentadapter` 通过统一接口处理与具体 Agent 的对话。Codex 实现和后续 Agent 实现均放在适配器包内，宿主公共能力保留在 `host`。
- `ipc` 持有私有 Unix Socket 协议和监听实现。Daemon 监听，CLI 与家目录控制作为客户端。保持本机端对 CLI 的零依赖。
- `localstore` 独占 `$CONNIE_HOME/data/daemon.db`，维护 WAL 和本机恢复状态。本机会话绑定文件的共享读写也由此包提供，供 CLI 和守护进程使用。
- `collabclient` 提供到 `/v1/collab` 的直连客户端。`identity` 管理 `$CONNIE_HOME/config/identity.json` 及 ID 生成。
- 禁止导入 `internal/server/...`。与协调端通过协议交互，禁止共用数据库或放宽现有受控会话和执行门禁。
