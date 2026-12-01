# Daemon 与宿主模块设计

本文说明本机执行与控制域（`server/internal/daemon/`、`host/`、`codexrpc/`、`control/`、`lifecycle/`、`cli/`、`privatefs/`、`process/`、`server/pkg/log/` 及 `scripts/`）在当前代码中的内部模块划分与关键链路。跨组件总图见 [architecture.md](architecture.md)，CLI 命令入口、参数与角色分流见 [cli.md](cli.md)，服务端协议见 [server.md](server.md)，本机表与文件字段见 [storage.md](storage.md)。

## 模块职责与私有目录边界

本机侧全部能力编译在同一个 `connie` 可执行文件内，本文聚焦受管生命周期、Unix Socket 控制面、协作守护进程与 Codex 宿主运行时（CLI 命令表面与分发细节见 [cli.md](cli.md)），底层统一受 `privatefs` 私有目录与原子文件约束保护：

```mermaid
flowchart TB
  subgraph Entry["命令行与受管生命周期"]
    CLI["cli (命令入口与角色分流，见 cli.md)"]
    LIFE["lifecycle (up / stop / status / doctor)"]
    PROC["process (进程身份采集 / Linux pidfd 信号)"]
  end

  subgraph ControlPlane["本机控制与日志封装"]
    CTRL["control (Unix Socket POST /control, Bearer user)"]
    LOG["server/pkg/log (结构化事件 / 受管读写与轮转)"]
    PFS["privatefs (0700 无软链目录 / 0600 单硬链原子读写 / flock)"]
  end

  subgraph DaemonCore["协作守护进程 (daemon)"]
    LOOP["Daemon.Cycle (500 ms 扫描 / 对账 / 结算 / 续签 / 投递)"]
    COOP["自主协作桥接 (登记摘要 / 两阶段 prepare / 短时凭据)"]
    LDB[("localstore (data/daemon.db, WAL STRICT)")]
    HTTP["daemon.HTTP (直连无代理 / 15s 超时)"]
  end

  subgraph HostLayer["Codex 宿主适配 (host / codexrpc)"]
    RT["host.Runtime (版本 / 登录态 / 只读无审批策略校验)"]
    RMOD["Router 运行时 (router-home: app-server stdio 或 exec)"]
    WMOD["Worker 子运行时 (worker-home: app-server stdio, <=48 绑定)"]
    RPC["codexrpc.Client (行分隔 JSON-RPC 2.0 / 动态工具拦截)"]
  end

  CLI --> LIFE
  CLI --> CTRL
  CLI --> HTTP
  CLI --> LOG
  LIFE --> PROC
  LIFE --> PFS
  CTRL --> LOOP
  CTRL --> COOP
  LOOP --> LDB
  LOOP --> HTTP
  LOOP --> RT
  LOOP --> LOG
  COOP --> LDB
  COOP --> HTTP
  RT --> RMOD
  RT --> WMOD
  RMOD --> RPC
  WMOD --> RPC
  LDB --> PFS
  DIAG --> PFS
```

### `$CONNIE_HOME` 目录与私有文件约束

`CONNIE_HOME` 未设置时默认为 `~/.connie`。`lifecycle` 初始化创建 `0700` 子目录：`run/`、`config/`、`data/`、`data/artifacts/`、`data/workspace/`、`logs/`、`router-home/`、`router-work/`、`worker-home/`，按需创建 `skills/collab/`、`router-home/skills/collab/` 与 `sessions/<daemon_id>/<session_id>/`。

`privatefs` 对所有本机私有路径强制执行三项校验：
- **目录（`CheckDirectory`）**：归属当前 UID、权限精确 `0700`、无特殊权限位，且 `EvalSymlinks` 与原路径一致（禁止符号链接）。
- **文件（`Open` / `Write`）**：以 `O_NOFOLLOW | O_CLOEXEC | O_NONBLOCK` 打开后经 `fstat` 验证为当前 UID、硬链接数 `1`、权限 `0600` 的普通文件；写入采用同目录 `.connie-*` 临时文件 `fsync` -> `rename` -> 父目录 `fsync`。
- **互斥锁（`Lock`）**：非阻塞 `flock(LOCK_EX | LOCK_NB)`，锁冲突统一映射为退出码 `4`。

## 受管生命周期、安装与诊断

### 发行打包与安装脚本

- **构建（`scripts/build-release.sh`）**：以 `CGO_ENABLED=0` 构建 `linux|darwin` 的 `amd64|arm64` 归档 `connie-<version>-<os>-<arch>.tar.gz`，内含 `connie`、`release.json` 与 `SHA256SUMS`。
- **安装（`scripts/install.sh` / `install.ps1`）**：从 GitHub Releases（支持 `CONNIE_VERSION`、`CONNIE_REPO`、`CONNIE_RELEASE_BASE_URL` 覆盖）下载并校验归档 SHA-256、成员白名单与内部清单后，经 `.lock` 原子安装至 `${CONNIE_HOME:-~/.connie}/bin/<version>/connie`；Windows 端经 `WSLENV` 在默认 WSL 2 发行版内调用 `install.sh`。

### 实例启停与门禁协议（`connie up` / `connie stop`）

`lifecycle.Instance.Up` 与 `Stop` 全程持有 `run/lifecycle.lock`：

| 阶段 | 核心动作与约束 |
| --- | --- |
| **引导与配置** | 首次运行生成 `config/identity.json`（随机 64hex `user`/`control` 与 `local-<24hex>` 的 `daemon_id`）及默认 `config/server.json`（初始授权 `$CONNIE_HOME/data/workspace` 下 `edit`）；将内置技能同步至 `$CONNIE_HOME/skills/collab/SKILL.md` 与 `$CONNIE_HOME/router-home/skills/collab/SKILL.md`（若已被用户修改且未传 `--force-skill` 则拒绝覆盖）。 |
| **参数一致性** | 默认 `port=8787`、`host_mode="real"`、`backend="app-server"`。若已有存活组件且请求了不同 `--port`/`--router-backend`，或 `run/instance.json` 已绑定另一 `host_mode`（`real` 与 `--mock` 不可在已有受管状态上直接切换），拒绝启动。`--no-open` 为兼容保留参数（完整命令标志见 [cli.md](cli.md#受管生命周期诊断与技能命令)）。 |
| **门禁拉起** | 先探活已有 Server（`/healthz` HMAC 挑战 + 配置哈希）；未运行时以 `Setsid=true` 拉起 `connie server`，记录内核进程身份至 `run/instance.json` 后向 `stdin` 写入单字节 `0x01` 放行（最长轮询 `25s`）。随后经 `run/d-<gen[:12]>.sock` 探活或门禁拉起 `connie daemon run --managed`（最长 `25s`）；若 Daemon 启动失败且 Server 为本次新拉起，自动停机回滚。`--foreground` 在收到终止信号时仅停止本次新拉起的组件代次。 |
| **认证停机** | `connie stop [--component server\|daemon\|all]` 先经 Unix Socket 发送 `{"op":"shutdown"}` 停 Daemon（5s 超时，兼容无清单时的非受管 `run/control.sock`），再调 `POST /_connie/shutdown` HMAC 停 Server（10s 超时），保留数据库与配置。独立隐藏诊断入口 `--signal-managed` / `--check-pidfd` 在 Linux 上用 `pidfd` 二次核验身份发信号（macOS 返回不支持码 `5`/`3`，入口说明见 [cli.md](cli.md#隐藏内部诊断仅测试覆盖与兼容入口)），主停机路径不自动降级发信号。 |

### 状态查询、健康诊断与日志白名单

- **`connie status` / `daemon status`**：汇总 Server HMAC 健康检查与 Daemon IPC `status`，返回 `running`、`degraded`（宿主未就绪）、`unhealthy` 或 `stopped`（`connie status` 返回退出码 `6`）。支持 `--watch`、`--worker <id>` 及 `--worker <id> --intervene`（完整标志、输出与退出码见 [cli.md](cli.md)）。
- **`connie doctor`**：校验 `$CONNIE_HOME` 与 `data/` 目录权限，对已存在的 `server.db` 与 `daemon.db` 执行只读 `PRAGMA quick_check(1)` 及附属 WAL/SHM 权限检查，并用临时库探测写能力（`localstore.ProbeWrite`）。
- **受管日志与 `connie logs`**：受管子进程经 `log.ManagedLog` 写入 `logs/server.log` 与 `daemon.log`（`0600`，`1 MiB` 轮转保留 `.1`）。`connie logs` 读取 `.1` 与当前文件（单文件上限 `4 MiB`），经 `log.ReadLogs` 白名单仅透传合规的 `time`、`level`、允许枚举内的 `event`/`operation`/`stage`/`result`/`reason`、安全整数 `elapsed_ms`/`event_seq`，以及 `sha256:` 格式的 `task_id_hash` 与 `message_id_hash`。见 [日志说明](../../server/pkg/log/LOGGING.md)。

## 本机控制通道（Unix Socket）

- **Unix Socket 控制协议（`control`）**：监听 `run/d-<gen[:12]>.sock`（非受管默认 `run/control.sock`，权限 `0600`），仅接受 `POST /control`、JSON 请求/响应 `<= 16 KiB` 且 `Bearer <identity.User>` 常量时间比对通过的调用；未建连错误封装为 `DialError`。支持三组 `op`：
  - **管理与用户**：`status`、`shutdown`、`approvals`、`open_session`、`worker_status`、`intervene`。
  - **受控会话**：`start_controlled`、`attach`、`controlled_context`、`controlled_question`、`detach_controlled`。
  - **自主会话**：`start_cooperative`、`attach_cooperative`、`member_credential`、`claim_cooperative`、`task_credential`。
- **CLI 协作调用入口**：命令分发、角色分流（本地 `binding.json` vs 直连 `/v1/collab/*`）、输出脱敏、`artifact add` 安全拦截与退出码规则见 [cli.md](cli.md)。

## Daemon 主循环：扫描、对账恢复、工作处理与出站队列

`Daemon.Run` 获取 `run/go-daemon.lock` 后打开 `data/daemon.db`，装配无代理/无压缩 `HTTP` 客户端与 `host.Runtime`，每 `500 ms` 互斥执行一轮 `Daemon.Cycle`：

```mermaid
flowchart TD
  START(["500 ms Tick (Daemon.Cycle)"]) --> READY{"ready == false?"}
  READY -- "是" --> CAPS["探测 Host.Probe() 并上报 POST /capabilities"]
  READY -- "否" --> SCAN
  CAPS --> SCAN["1. scan: 从 checkpoint 分页拉取 /work 并展开 detail_cursor"]
  SCAN --> EPOCH{"server_epoch 变化?"}
  EPOCH -- "是" --> INV["清空 Daemon 与 Host 内存凭据缓存"] --> SAVE
  EPOCH -- "否" --> SAVE["SavePage 原子写入 CollabInbox / LocalClaimRecovery / cursor"]
  SAVE --> REC["2. recover: 按 task/spawn -> wake 顺序向宿主对账并退休已结案 Router"]
  REC --> FLUSH1["3. flush: 按交付键分组保序冲刷 ReadyOutbox"]
  FLUSH1 --> COMP["4. completeTasks: 读取原生终态 -> 入队 stopped + 提交 /reports -> 确认水位后 Release"]
  COMP --> REF["5. refreshPending: 为存活会话申请/续签角色凭据 (提前 1 分钟)"]
  REF --> PROC["6. process: 消费 wake / spawn / task / cancel 及投递项"]
  PROC --> FLUSH2["7. flush: 尾轮冲刷 Outbox 并置 ready = true"]
```

### Daemon WebSocket 保活

Daemon 在后台向配置的 Server 建立 `GET /v1/collab/daemons/{daemon_id}/connect` WebSocket 连接，沿用 Server 的 HTTP 或 HTTPS 对应的 `ws` 或 `wss`，使用 `Authorization: Bearer <daemon_token>`。握手超时为 10 秒，读空闲超时为 75 秒，收到 Ping 时刷新读截止时间，并以 5 秒写超时回复 Pong。

连接成功后清零重试计数。临时断连按 1 秒至 30 秒的指数退避加抖动重连；收到关闭码 `4005`（Server 停机）时按 200 毫秒快速重连。握手返回 `403`、连接被替换（`4002`）或凭据到期（`4004`）时停止重连并记录诊断。Daemon 自身停机时发送 `1000 client_shutdown` 并关闭连接。工作扫描、认领和回执仍由 HTTP 主循环处理。

### 对账恢复与出站队列

#### 活动认领恢复

`recover` 先处理 `task` 和 `spawn`，再处理 Router 的 `wake`，让服务端先对账同一空间内结果未知的任务。

```mermaid
flowchart TD
  scan["扫描到活动认领"] --> boundary{"是仍处于 claiming 的任务？"}
  boundary -->|"是，尚未调用 Host.Start"| release["释放本地预留"]
  release --> retryable{"认领及 Worker 绑定有效且未取消？"}
  retryable -->|"是"| retry["保留 claiming，重试认领"]
  retryable -->|"否"| unstarted["入队 failed，附 not_started=true"]
  boundary -->|"否"| inspect["调用 Host.Reconcile 核实宿主状态"]
  inspect -->|"Router 宿主不可达且满足恢复条件"| resume["接回原 Codex 线程"]
  inspect --> result["按宿主证据对账"]
  resume --> result
  result -->|"确认原认领仍在运行且可以恢复"| running["入队 reconcile，附当前 server_epoch"]
  result -->|"确认终态"| stopped["沿终态处理流程结案"]
  result -->|"无法确认"| unknown["标记或保留 unknown"]
  running --> ack["服务端确认并刷新角色凭据"]
  ack --> deliver["继续投递仍在排队的 Router 消息"]
```

- **Router** 仅在控制端授权、认领和会话均匹配，服务端状态为 `unknown` 且没有要求重新唤醒时尝试接回。优先使用保存的原生线程 ID，旧记录可按私有工作目录查找唯一匹配的线程。接回时校验线程、目录、空闲状态和沙箱策略，且不启动新轮次。恢复凭据在服务端确认同一认领前不可使用。已投递或结果未知的消息维持原状态。
- **Router 结案**后，如果本轮完整扫描已无对应认领且本地 `controller_grant` 匹配，Daemon 标记 `completed` 并调用 `RetireRouter` 释放容量。单 Daemon 最多维持 3 个活跃 Router。
- **后台 Worker** 在处理排队任务时发现原宿主绑定失效，可凭已完成挂载的启动记录接回同一 Codex 线程。旧记录需要与 Worker、启动、任务、轮次匹配的持久执行证据。接回后沿用原只读沙箱认领任务。上一任务启动结果不明时继续对账，该 Worker 暂停接收新任务。

#### 分组保序出站队列

`ReadyOutbox` 按 `COALESCE(claim_id, work_id, id)` 分组，跳过已隔离记录。每组只检查最早一条记录是否已到重试时间，等待中的队头只阻塞本组。`flush` 每轮最多发送 24 条。

```mermaid
flowchart TD
  head["从各组取已到期的最早记录"] --> send["发送事件或投递回执"]
  send --> outcome{"发送结果"}
  outcome -->|"ACK 覆盖事件序号或匹配工作 ID"| commit["同一事务写入 LocalEvent 并删除队列记录"]
  outcome -->|"暂时失败或 ACK 无法确认"| retry["保存重试时间和诊断"]
  outcome -->|"确定性 HTTP 错误"| quarantine["隔离记录并保存诊断"]
  commit --> next["继续检查可发送的队头"]
  retry --> next
  quarantine --> next
```

重试间隔按 `500ms * 2^attempts` 指数增长，本地退避上限为 30 秒，并遵守更长的 `Retry-After`。HTTP `400`、`403`、`404`、`410`、`413`、`422` 进入隔离。HTTP `409` 中 `not_ready` 和 `sequence_gap` 进入重试，其余进入隔离。重试和隔离均写入 `LocalDiagnostic`。

### 工作处理与消息投递

`process` 遍历 `CollabInbox` 时，所有可能产生宿主副作用的动作均以本地持久化状态作为崩溃边界：

| 工作项类型 | 持久边界与执行流程 |
| --- | --- |
| **`wake`（非纯通知）** | 校验 `Resume` 且活跃 Router `< 3` -> `POST /claims` -> 落盘 `CollabRouter(starting)` -> 签发 `router` 凭据调 `Host.StartRouter` -> 入队 `started` 并冲刷后（真实 `app-server` 模式）经 `Host.Input` 发送首轮协调提示。 |
| **`spawn`** | 校验 `BackgroundSpawn`、目录归属 `Workspace` 且复算 `binding_hash` 一致 -> 认领并调 `/spawns/{id}/consume` -> 落盘 `CollabLaunch(starting)` -> `Host.Launch` 无窗拉起（若 `visible` 或 `intervenable` 为 `true` 则置 `unknown`）-> 入队 `started`、凭 `attach_proof` 挂载空间并入队 `bound`。 |
| **`task`** | `Host.Reserve` 独占预留 Worker 会话 -> 落盘 `CollabQueue(claiming)` -> `POST /claims` 并签发任务凭据 -> **先落盘 `CollabQueue(starting)` 再调 `Host.Start`** -> 拿到 `turn_id` 后入队 `started`（失败入队 `unknown`）。 |
| **`cancel`** | 锁存 `CollabQueue.cancel_requested=true`；若正处于 `running` 且有 `turn_id`，调 `Host.Interrupt` 发送 `turn/interrupt` 并入队一次 `cancel_ack`。 |
| **投递类（`steer` / `message` / `reply` / `result_available` / `question` / 通知型 `wake`）** | 调用 `Host.Steer` 或 `Host.Input` 前**先将 `CollabInbox.delivery_state` 落盘为 `"dispatching"`**（崩溃重启后见到 `"dispatching"` 直接回执 `unknown` + `host_unconfirmed`，不重复注入；宿主返回 `ErrBusy` 则退回 `"queued"` 下轮重试）。 |

## 已有会话自主协作链路

自主协作与受控宿主在会话归属、凭据续签及轮次驱动上完全分离：

```mermaid
flowchart LR
  subgraph CoopMode["自主协作会话 (CLI + Daemon 桥接)"]
    BIND[("sessions/.../binding.json (lock 保护: pending_attach / pending_claim / pending_report)")]
    CCLI["CLI (attach / inbox / claim / report)"]
    CIPC["Daemon IPC (登记摘要 / 两阶段 prepare / 短时凭据)"]
    CCLI <--> BIND
    CCLI -- "Unix Socket" --> CIPC
  end

  subgraph ControlledMode["受控宿主运行时 (Daemon + host.Runtime)"]
    RUNT["Router (router-home · 8 个协调动态工具)"]
    WUNT["受控 Worker (worker-home · Reserve/Start/CollabHost/Release · 4 个任务动态工具)"]
  end

  SRV["Server (/v1/collab/*)"]
  CIPC -- "registration_hash / cooperative-prepare / tokens" --> SRV
  CCLI -- "Bearer 成员/任务凭据 (401 或 Stale 403 自动重签重试)" --> SRV
  RUNT -- "item/tool/call 经 Daemon.hostTool 代理" --> SRV
  WUNT -- "report 缓存 summary，turn/completed 落盘后上报" --> SRV
```

Daemon 侧在 `daemon/session.go` 中承担自主协作桥接（CLI 侧会话锁、`binding.json` 持久化、自报参数约束与重放规则见 [cli.md](cli.md#四类调用路由规则)）：
1. **登记摘要校验与保存**：处理 `start_cooperative` / `attach_cooperative` 时校验 `cs_*` 会话 ID、64hex `registration` 及本地 `cwd` 处于 `Workspace` 授权范围内，仅向 Server 提交 `SHA256(registration)` 并在 `LocalSession` 记录 `cooperative:<session_id>`（若存在同会话旧摘要，先调 `/cooperative-membership` 确认已 `detached`）。
2. **两阶段认领准备与三态结果分类**：处理 `claim_cooperative` 时先经两次 `/cooperative-prepare` 校验本地 `cwd` 真实存在且位于任务 `scope` 与控制端 `grant` 内，再代调 `/claims`（遇认证失效时支持单次刷新重试）；失败时按 `claim_outcome` 返回 `not_sent`、结构化业务拒绝 `rejected` 或网络未决 `unknown`（`claim_outcome_unknown`），供 CLI 决定清空或保留本地 `pending_claim`。
3. **短时凭据按需签发与刷新**：处理 `member_credential` 与 `task_credential` 时核对 `LocalSession` 登记摘要与 `membership_epoch`，调 `POST /v1/collab/tokens` 返回绑定当前 `server_epoch` 的短时凭据，并支持 `refresh=true` 绕过缓存强制重签。

## Codex 宿主运行时与 JSON-RPC 适配

- **隔离环境与策略门禁（`host.New`）**：
  - `mock` 模式在内存直接模拟线程与回执；`real` 模式锁定 `CONNIE_CODEX_BIN`（默认 `codex`）启动时的 inode、大小与修改时间（每次执行前重验），通过 `safeHome` 强制 `router-home` / `worker-home` 为独立于 `~/.codex` 的 `0700` 私有目录，并将子进程 `HOME`、`CODEX_HOME` 与 `XDG_*` 全部重定向至隔离家目录。
  - 公共门禁校验正式版 `>= 0.165.0`（拒绝预发布版）及 `codex login status` 已登录，并强制设置 `approval_policy="never"`、`web_search="disabled"`、`mcp_servers={}`，关闭 `unified_exec`、`hooks`、`apps`、`remote_plugin`、`tool_suggest`。门禁未通过时置为 `state="degraded"` 并记录具体 `reason`，进程仍可启动。
  - 受控 Worker 和 `--router-backend exec` 使用 `workerPolicy`，设置 `sandbox_mode="read-only"`、`features.shell_tool=false` 和 `features.skills=false`。Router `app-server` 使用 `routerPolicy`，开启 shell，在 `thread/start` 中省略 `environments` 以使用默认本机执行环境。`workspace-write` 仅允许写入该会话的私有目录 `router-work/<session_id>`，禁止网络访问和将系统临时目录加入可写范围。必要的协作规则通过 `developerInstructions` 随线程创建传入，已安装的 Skill 可供查阅。
  - 协调工具通过 stdio 由 Daemon 代为访问 Server。在 macOS 的 Codex 0.165.0 上，Router shell 的网络隔离也阻止回环 HTTP，因此 shell 内的 CLI 无法直接通过 HTTP 访问本机 Server。
- **双后端与动态工具（`codexrpc` / `host`）**：
  - **`app-server`（Router 默认后端与受控 Worker 唯一后端）**：通过 `codex app-server --listen stdio://` 行分隔 JSON-RPC 2.0 通信（单帧 `<= 1 MiB`、出站并发 `16`、单调用超时 `15s`），建连时经 `initialize` -> `initialized` -> `config/read` -> `thread/start` 回读确认角色对应的沙箱策略，并注入动态工具（Router：`space`、`workers`、`log`、`spawn`、`dispatch`、`steer`、`cancel`、`finish`；Worker：`context`、`ask`、`report`、`workspace_list`）。单绑定轮次严格排他并设 `10 分钟` 看门狗；仅收到匹配 `(threadId, turnId)` 的 `turn/completed` 时才将终态与缓存的 `summary` 先持久化到 `CollabHost`，再向 Daemon 暴露。
  - **`exec`（仅 Router 可选 `--router-backend exec`）**：按轮次调用 `codex exec [resume <thread_id>] --json`，从最终 `agent_message` 解析单条工具调用 JSON 回调 `Daemon.hostTool`。PMO 自然语言最终回复由 Router `app-server` 交接给 Daemon，再由 `Cycle` 调用 `flushRouterReplies` 异步写回。`exec` 后备仅支持上述 JSON 工具调用，无法执行 Shell CLI 或 PMO 自然语言写回。跨组件总图见 [architecture.md](architecture.md#pmo-最终回复写回流程)。
- **受控 Worker 容量与无窗约束**：`EnableWorker` 最多维护 `48` 个受控绑定，`Visible` 能力固定为 `false`。主代码 `Runtime.Launch` 固定传入空终端启动器（`launchWorker(ctx, s, nil)`），所有受控 Worker 均为后台无窗会话（`visible=false`、`intervenable=false`、`delegate=true`，请求 `--intervene` 返回 `409 not_intervenable`）；`host/terminal.go` 中的终端发现、`worker-terminal` 子命令与 `Takeover` 交互逻辑当前仅在单元测试中直接覆盖（CLI 入口说明见 [cli.md](cli.md#隐藏内部诊断仅测试覆盖与兼容入口)）。
