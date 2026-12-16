# Daemon 与宿主模块设计

本文说明本机执行与控制域（`internal/local/daemon/`、`internal/local/host/`、`internal/local/agentadapter/`、`internal/local/ipc/`、`internal/cli/home/`、`internal/cli/`、`internal/pkg/privatefs/`、`internal/pkg/process/`、`internal/pkg/slogx/` 及 `scripts/`）在当前代码中的内部模块划分与关键链路。跨组件总图见 [architecture.md](architecture.md)，CLI 命令入口、参数与角色分流见 [cli.md](cli.md)，服务端协议见 [server.md](server.md)，本机表与文件字段见 [storage.md](storage.md)。

## 模块职责与私有目录边界

本机侧全部能力编译在同一个 `connie` 可执行文件内，本文聚焦受管生命周期、Unix Socket 控制面、协作守护进程与 Codex 宿主运行时（CLI 命令表面与分发细节见 [cli.md](cli.md)），底层统一受 `privatefs` 私有目录与原子文件约束保护：

```mermaid
flowchart TB
  subgraph Entry["命令行与受管生命周期"]
    CLI["cli (命令入口与角色分流，见 cli.md)"]
    LIFE["cli/home (up / stop / status / doctor)"]
    PROC["process (进程身份采集 / Linux pidfd 信号)"]
  end

  subgraph ControlPlane["本机控制与日志封装"]
    CTRL["ipc (Unix Socket POST /control, Bearer user)"]
    LOG["internal/pkg/slogx (结构化事件 / 受管读写与轮转)"]
    PFS["privatefs (0700 无软链目录 / 0600 单硬链原子读写 / flock)"]
  end

  subgraph DaemonCore["协作守护进程 (daemon)"]
    LOOP["Daemon.Cycle (500 ms 扫描 / 对账 / 结算 / 续签 / 投递)"]
    COOP["自主协作桥接 (登记摘要 / 两阶段 prepare / 短时凭据)"]
    LDB[("localstore (data/daemon.db, WAL STRICT)")]
    HTTP["daemon.HTTP (直连无代理 / 15s 超时)"]
  end

  subgraph HostLayer["Codex 宿主适配 (host / agentadapter)"]
    RT["host.Runtime (版本 / 登录态 / 沙箱策略校验)"]
    RMOD["Router 运行时 (router-home: app-server stdio 或 exec)"]
    WMOD["Worker 子运行时 (worker-home: app-server stdio, <=48 绑定)"]
    RPC["agentadapter.Session (行分隔 JSON-RPC 2.0 / 动态工具拦截)"]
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

`CONNIE_HOME` 未设置时默认为 `~/.connie`。`cli/home` 初始化创建 `0700` 子目录：`run/`、`config/`、`data/`、`data/artifacts/`、`data/message-attachments/`、`data/workspace/`、`logs/`、`router-home/`、`router-work/`、`worker-home/`，按需创建 `skills/collab/`、`router-home/skills/collab/` 与 `sessions/<daemon_id>/<session_id>/`。

`privatefs` 对所有本机私有路径强制执行三项校验：
- **目录（`CheckDirectory`）**：归属当前 UID、权限精确 `0700`、无特殊权限位，且 `EvalSymlinks` 与原路径一致（禁止符号链接）。
- **文件（`Open` / `Write`）**：以 `O_NOFOLLOW | O_CLOEXEC | O_NONBLOCK` 打开后经 `fstat` 验证为当前 UID、硬链接数 `1`、权限 `0600` 的普通文件；写入采用同目录 `.connie-*` 临时文件 `fsync` -> `rename` -> 父目录 `fsync`。
- **互斥锁（`Lock`）**：非阻塞 `flock(LOCK_EX | LOCK_NB)`，锁冲突统一映射为退出码 `4`。

## 受管生命周期、安装与诊断

### 发行打包与安装脚本

- **构建（`scripts/build-release.sh`）**：以 `CGO_ENABLED=0` 构建 `linux|darwin` 的 `amd64|arm64` 归档 `connie-<version>-<os>-<arch>.tar.gz`，内含 `connie`、`release.json` 与 `SHA256SUMS`。
- **安装（`scripts/install.sh` / `install.ps1`）**：从 GitHub Releases（支持 `CONNIE_VERSION`、`CONNIE_REPO`、`CONNIE_RELEASE_BASE_URL` 覆盖）下载并校验归档 SHA-256、成员白名单与内部清单后，经 `.lock` 原子安装至 `${CONNIE_HOME:-~/.connie}/bin/<version>/connie`；Windows 端经 `WSLENV` 在默认 WSL 2 发行版内调用 `install.sh`。

### 实例启停与门禁协议（`connie up` / `connie stop`）

`home.Instance.Up` 与 `Stop` 全程持有 `run/lifecycle.lock`：

| 阶段 | 核心动作与约束 |
| --- | --- |
| **引导与配置** | 首次运行生成 `config/identity.json`（随机 64hex `user`/`control` 与 `local-<24hex>` 的 `daemon_id`）及默认 `config/server.json`（初始授权 `$CONNIE_HOME/data/workspace` 下 `edit`）；将内置技能同步至 `$CONNIE_HOME/skills/collab/SKILL.md` 与 `$CONNIE_HOME/router-home/skills/collab/SKILL.md`（若已被用户修改且未传 `--force-skill` 则拒绝覆盖）。 |
| **参数一致性** | 默认 `port=8787`、`host_mode="real"`、`backend="app-server"`。若已有存活组件且请求了不同 `--port`/`--router-backend`，或 `run/instance.json` 已绑定另一 `host_mode`（`real` 与 `--mock` 不可在已有受管状态上直接切换），拒绝启动。`--no-open` 为兼容保留参数（完整命令标志见 [cli.md](cli.md#受管生命周期诊断与技能命令)）。 |
| **门禁拉起** | 先探活已有 Server（`/healthz` HMAC 挑战 + 配置哈希）；未运行时以 `Setsid=true` 拉起 `connie server`，记录内核进程身份至 `run/instance.json` 后向 `stdin` 写入单字节 `0x01` 放行（最长轮询 `25s`）。随后经 `run/d-<gen[:12]>.sock` 探活或门禁拉起 `connie daemon run --managed`（最长 `25s`）；若 Daemon 启动失败且 Server 为本次新拉起，自动停机回滚。`--foreground` 在收到终止信号时仅停止本次新拉起的组件代次。 |
| **认证停机** | `connie stop [--component server\|daemon\|all]` 先经 Unix Socket 发送 `{"op":"shutdown"}` 停 Daemon（5s 超时，兼容无清单时的非受管 `run/control.sock`），再调 `POST /_connie/shutdown` HMAC 停 Server（10s 超时），保留数据库与配置。独立隐藏诊断入口 `--signal-managed` / `--check-pidfd` 在 Linux 上用 `pidfd` 二次核验身份发信号（macOS 返回不支持码 `5`/`3`，入口说明见 [cli.md](cli.md#隐藏内部诊断仅测试覆盖与兼容入口)），主停机路径不自动降级发信号。 |

### 状态查询、健康诊断与日志白名单

- **`connie status` / `daemon status`**：汇总 Server HMAC 健康检查与 Daemon IPC `status`，返回 `running`、`degraded`（宿主未就绪）、`unhealthy` 或 `stopped`（`connie status` 返回退出码 `6`）。支持 `--watch`、`--worker <id>` 及 `--worker <id> --intervene`（完整标志、输出与退出码见 [cli.md](cli.md)）。
- **`connie doctor`**：校验 `$CONNIE_HOME` 与 `data/` 目录权限，对已存在的 `server.db` 与 `daemon.db` 执行只读 `PRAGMA quick_check(1)` 及附属 WAL/SHM 权限检查，并用临时库探测写能力（`localstore.ProbeWrite`）。
- **受管日志与 `connie logs`**：受管子进程经 `slogx.ManagedLog` 写入 `logs/server.log` 与 `daemon.log`（`0600`，`1 MiB` 轮转保留 `.1`）。`connie logs` 读取 `.1` 与当前文件（单文件上限 `4 MiB`），经 `slogx.ReadLogs` 白名单仅透传合规的 `time`、`level`、允许枚举内的 `event`/`operation`/`stage`/`result`/`reason`、安全整数 `elapsed_ms`/`event_seq`，以及 `sha256:` 格式的 `task_id_hash` 与 `message_id_hash`。IM 适配器随 Server 运行，事件写入 `server.log`。见 [日志说明](../../internal/pkg/slogx/LOGGING.md)。

## 本机控制通道（Unix Socket）

- **Unix Socket 控制协议（`ipc`）**：监听 `run/d-<gen[:12]>.sock`（非受管默认 `run/control.sock`，权限 `0600`）。`POST /control` 要求 JSON 请求和响应不超过 16 KiB，使用 `identity.User` 鉴权。未建连错误封装为 `DialError`。支持三组 `op`：
  - **管理与用户**：`status`、`shutdown`、`approvals`、`open_session`、`worker_status`、`intervene`。
  - **受控会话**：`start_controlled`、`attach`、`controlled_context`、`controlled_send`（兼容旧 `controlled_question` IPC）、`detach_controlled`。
  - **自主会话**：`start_cooperative`、`attach_cooperative`、`member_credential`、`claim_cooperative`、`task_credential`。
- 工作台通过 `passkey_approval` 操作提交命令决定和启动验证。旧 `router_command_approval` 操作经过相同验证。无密钥时拒绝授权。
- **受管 Router CLI** 使用同一 Socket 的 `POST /router`，由启动或恢复时生成的本机会话凭据授权，单条消息上限为 4 MiB。Daemon 核验 Router 仍在处理活跃回合，并从宿主绑定取项目与认领，再以对应角色向 Server 转发。凭据临近到期时会更新。Server 拒绝凭据时，Daemon 重签并保留原请求 ID 重试一次。本机会话凭据仅接受 Router 协作请求，绑定关闭或替换后失效。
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

### 重启后恢复策略

Daemon 重启或发现 Server 已重启时，会从上次完整扫描的位置重新拉取工作，核对本地执行记录和 Codex 的实际状态。它先检查 Worker 任务和启动申请（`task`、`spawn`），再核对同一项目的 Router（`wake`）。

```mermaid
flowchart TD
  scan["扫描到活动认领"] --> boundary{"是仍处于 claiming 的任务？"}
  boundary -->|"是，尚未调用 Host.Start"| release["释放本地预留"]
  release --> retryable{"认领及 Worker 绑定有效且未取消？"}
  retryable -->|"是"| retry["保留 claiming，重试认领"]
  retryable -->|"否"| unstarted["入队 failed，附 not_started=true"]
  boundary -->|"否"| inspect["向 Codex 核实原会话或任务状态"]
  inspect -->|"Router 宿主不可达且满足恢复条件"| resume["接回原 Codex 线程"]
  inspect -->|"其他情况"| result["根据宿主返回的证据判断状态"]
  resume --> result
  result -->|"确认原认领仍在运行且可以恢复"| running["入队 reconcile，附当前 server_epoch"]
  result -->|"确认终态"| stopped["沿终态处理流程结案"]
  result -->|"无法确认"| unknown["标记或保留 unknown"]
  running --> ack["服务端确认并刷新角色凭据"]
  ack -->|"恢复的是 Router"| deliver["继续投递仍在排队的消息"]
```

- **Router** 仅在控制端授权、认领和会话均匹配，服务端状态为 `unknown` 且没有要求重新唤醒时尝试接回。优先使用保存的原生线程 ID，旧记录可按私有工作目录查找唯一匹配的线程。接回时校验线程、目录、空闲状态和沙箱策略，且不启动新轮次。恢复凭据在服务端确认同一认领前不可使用。已投递或结果未知的消息维持原状态。
- **Router 结案**后，如果本轮完整扫描已无对应认领且本地 `controller_grant` 匹配，Daemon 标记 `completed` 并调用 `RetireRouter` 释放容量。单 Daemon 最多维持 3 个活跃 Router。
- **后台 Worker** 在处理排队任务时发现原宿主绑定失效，会凭已完成挂载的启动记录尝试接回同一 Codex 线程。旧记录需要与 Worker、启动、任务、轮次匹配的持久执行证据。接回依赖 Codex 已保存原线程，尚未运行首轮的线程可能无法恢复。Codex 拒绝接回时，该任务继续排队，其他工作可继续处理。用 `connie status --worker <id>` 可查到 `worker_resume_rejected`。上一任务启动结果不明时继续对账，该 Worker 暂停接收新任务。
- **中断任务** 如果 Daemon 没收到终态，先查已落盘的执行回执。对于仍显示 `unknown`、且已保存轮次 ID 的后台任务，再查 Connie 专用 Worker 目录中的原 Codex 记录。只有启动记录、Worker 会话和目录都吻合，且 Codex 明确记载同一轮已中断时，才以「已取消」补报原任务。服务端确认后释放任务占用。如果记录缺失或证据不足，任务继续显示 `unknown`。这条恢复路径不会重跑原任务。

### 出站队列如何确认与重试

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
| **PMO 会话配图** | Daemon 凭现有连接凭据读取消息原图，核对媒体类型、字节长度和 SHA-256 后，将图片字节随文字交给 `Host.Input`。取图在落盘 `dispatching` 前进行。宿主的 `turn-images-*` 是随回合清理的临时目录，Server 将原图持久化到独立的聊天附件目录（`--message-attachments`）。 |
| **投递类（`steer` / `message` / `reply` / `result_available` / `question` / `worker_ready` / 通知型 `wake`）** | 调用 `Host.Steer` 或 `Host.Input` 前**先将 `CollabInbox.delivery_state` 落盘为 `"dispatching"`**（崩溃重启后见到 `"dispatching"` 直接回执 `unknown` + `host_unconfirmed`，不重复注入；宿主返回 `ErrBusy` 则退回 `"queued"` 下轮重试）。 |

<a id="工作台接入本机会话"></a>

<a id="已有会话自主协作链路"></a>

## 本地存量会话的接入与协作

Daemon 只读获取本机 `binding.json` 的快照。绑定文件通过原子替换写入，列表读取无需加锁，也不会创建绑定目录、创建 `lock` 或改写 `binding.json`。无绑定、无法读取绑定、本机状态为 `detached`，或同项目状态为 `pending_attach` 时返回 `available`。其他项目的 `pending_attach` 仍返回 `bound_to_other`。

本机状态为 `attached` 或 `detaching` 时，Daemon 沿用接入流程的 `cooperative_status` 核对服务端成员状态。服务端确认 `detached` 后，该会话在所有项目中均返回 `available`。核对失败时按本机绑定的所属项目分类，当前项目返回 `attached_to_current`，其他项目返回 `bound_to_other`。工作台将缺省值视为 `available`，并在勾选前禁用两种已绑定会话。接入时仍会重新校验绑定。

```mermaid
sequenceDiagram
  actor U as 工作台用户
  participant S as Server
  participant D as 本机 Daemon
  participant A as 本地存量会话

  U->>S: 打开接入会话选择器
  S->>S: 校验项目所有权
  S->>D: 通过私有 Unix Socket 查询本机会话
  D->>D: 解析 Agent 数据根目录并校验会话文件
  D->>D: 只读获取 binding.json 快照
  opt 本机状态为 attached 或 detaching
    D->>S: 核对服务端成员状态
    S-->>D: 返回成员状态
  end
  D->>D: 按成员状态与项目判断可用性
  D-->>S: 返回各 Agent 的候选会话及 availability
  S-->>U: 显示会话及绑定状态，禁用已绑定项
  U->>S: 选中会话并确认接入
  S->>D: 校验项目所有权后转发接入请求
  D->>D: 加锁读写 CLI 共用的 binding.json
  alt 会话已接入同一项目
    D-->>S: 返回已有成员
  else 新登记
    D->>S: 用会话名称登记 Worker
    Note over D,S: 会话可以从项目范围外的现有目录加入并领取任务
    S-->>D: 返回成员和成员代次
    D-->>S: 返回接入结果
  end
  S-->>U: 在项目中显示 Worker

  opt 宿主支持主动提醒
    D->>D: 校验逻辑会话 ID、原生线程和工作目录
    D->>S: 按成员和代次读取下一页收件箱
    S-->>D: 返回收件箱条目
    opt 未读条目标记 detail_required
      D->>S: 预取条目详情
      S-->>D: 返回条目详情
    end
    D->>D: 按 prompt 预算拆批
    D->>D: 保存本机投递游标
    D-->>A: 用 codex queue 发出内联正文的提醒
  end
  A->>D: 通过 CLI 获取短时成员凭据
  A->>S: 用 connie inbox 执行协议 read/ack
  A->>D: 通过 CLI 请求认领任务
  D->>S: 核对登记目录后认领
  A->>S: 用任务凭据汇报进度和结果
```

接入与投递共用[三层协作指令](architecture.md#提醒与执行)。Codex 受管线程在 `thread/start` 和 `thread/resume` 时接收通用指令和角色规则，继续使用用户已选择的个人指令。尚未绑定空间的 Worker 以投递中的空间 ID 为准。已批准的 Worker 角色名随启动记录保存，启动或恢复后的首轮以带引号的普通输入传递。角色名、消息正文和引用都不会成为开发者指令。`exec` 后端只在首轮附上通用指令，并保留原有 JSON 操作格式。

自主 Codex 会话的首个有效队列提醒包含接入指令。Daemon 按成员 ID 和成员代次保存引导标记，与投递游标一起提交。空页或仅含已读条目的页面不会消耗首次引导。若队列进程未能启动，则回滚游标和引导标记。投递结果不确定时沿用原有防重策略。Daemon 预取标为 `detail_required` 的未读详情，按 120 KiB 预算拆批，长正文按 UTF-8 边界截断，后续条目留到下轮。每条提醒各自标明任务、消息、回复或取消及对应的处理方式。

CLI 接入时直接返回通用指令。在工作台接入的仅拉取型会话首次成功读取收件箱时收到指令。不会向已有会话额外发送独立的启动消息。读取后仍由 Agent 主动确认已读。无法在会话内执行 CLI 的 Router 后端保留不支持的收件箱条目，投递回执记为 `unsupported`。

受控 Worker 的 CLI 发信由 Daemon 校验本机会话后转交到 `POST /v1/collab/spaces/:space/router/messages`，宿主的原生 `ask` 也走同一路径。Router 接到 Worker 来信时，提醒提示用 `connie send --target WORKER_ID --reply-to WORK_ID` 跟进。PMO 自动写回只绑定携带匹配 `message_id` 的非通知用户消息。

Daemon 在 `internal/local/daemon/session.go` 中处理本地存量会话的登记、任务认领和凭据申请。CLI 的会话绑定和重试规则见 [CLI 如何操作本地存量会话](cli.md#cli-如何操作本地存量会话)。

1. **登记摘要校验与保存**。处理 `start_cooperative` / `attach_cooperative` 时校验 `cs_*` 会话 ID、64hex `registration` 和本地工作目录，只向 Server 提交 `SHA256(registration)` 并在 `LocalSession` 保存登记。CLI 更换项目时先通过 `cooperative_status` 查询旧绑定。确认 `detached` 后，CLI 才会生成新的登记摘要并请求加入。Daemon 收到新摘要时再次核对旧绑定。
2. **两阶段认领准备与三态结果分类**。处理 `claim_cooperative` 时，Daemon 通过两次 `/cooperative-prepare` 确认登记目录存在且一致，Server 核验任务范围属于空间范围。核验后，Daemon 代调 `/claims`，凭据失效时支持刷新重试一次。实际文件访问由宿主沙箱和审批策略决定。失败时按 `claim_outcome` 返回 `not_sent`、结构化业务拒绝 `rejected` 或网络未决 `unknown`（`claim_outcome_unknown`），供 CLI 决定清空或保留本地 `pending_claim`。
3. **短时凭据按需签发与刷新**：处理 `member_credential` 与 `task_credential` 时核对 `LocalSession` 登记摘要与 `membership_epoch`，调 `POST /v1/collab/tokens` 返回绑定当前 `server_epoch` 的短时凭据，并支持 `refresh=true` 绕过缓存强制重签。

## Daemon 如何运行 Codex

Daemon 在后台启动 Codex，管理 Router 和受控 Worker 的会话。两者默认通过 Codex 的 `app-server` 工作。Router 还可以显式选择 `exec` 后端。测试使用的 `mock` 模式在内存中模拟会话和回执。

### 启动前检查

1. Daemon 使用 `CONNIE_CODEX_BIN` 指定的二进制，默认查找 `codex`。显式路径必须为绝对路径，失效后停止查找。裸命令按进程 PATH、登录 Shell 的 PATH 查找。macOS 再从系统和用户 Applications 里的 ChatGPT.app 或 Codex.app 查找内置 Codex。登录 Shell 的目录列表缓存 30 分钟。启动后每两分钟复查缺失的工具、授权和可用性变化。每次启动 Codex 子进程前，都会核对二进制的文件身份、大小和修改时间。
2. Router 和 Worker 分别使用 `router-home` 和 `worker-home`，独立于用户的 `~/.codex`。目录权限为 `0700`。Codex 进程的 `HOME`、`CODEX_HOME` 和相关 `XDG_*` 路径指向各自的私有目录。app-server Router 和经批准启动的后台 Worker 的 Shell 命令使用本机用户的 `HOME`，因此 Git 可以读取该用户主目录下的配置。Daemon 在启动时核对这一设置。
3. Daemon 检查 Codex 版本是否达到 `0.165.0`，并通过 `codex login status` 检查对应私有目录的登录状态。宿主未通过版本、登录或策略校验时，Daemon 仍可启动，状态会标为 `degraded` 并记录原因。启用 Google 登录时，工作台启动检查会提示缺失的 Codex 登录。用户点击登录后，Daemon 只在未登录的独立目录中依次启动官方登录流程，并重新验证版本、沙箱和宿主能力。验证成功后重新上报能力，继续领取排队的消息。

### Codex 环境继承

工作台登录的实例所有者可以在设置中管理本机环境。Daemon 仅向已认证的本机工作台返回能力、选项名称及选择状态。会话选择列表由用户单独请求。协调服务的能力注册不携带个人配置、凭据或 MCP 请求头。工具发现、登录状态、启动探测和项目内的实际恢复结果分别报告。配置了 API Key 时，登录检查无法证明请求会成功。

也可在停服后写入 `$CONNIE_HOME/config/codex.json`（`0600`）。以下示例仅给 Router 启用一个技能。

```json
{
  "router": {
    "auth": false,
    "preferences": false,
    "skills": { "mode": "selected", "names": ["review"] },
    "mcp": { "mode": "off" }
  },
  "worker": {
    "auth": false,
    "preferences": false,
    "skills": { "mode": "off" },
    "mcp": { "mode": "off" }
  },
  "history": { "mode": "all" }
}
```

- `off` 禁用，`selected` 仅加载 `names` 中的项，`all` 包含以后新增的可用项。默认不继承登录、偏好、技能和 MCP。默认历史选择范围为已有会话列表，用户逐个接入。历史范围限制列表、接入与自动提醒，`names` 使用本机会话逻辑 ID。已有客户端的环境和权限保持原样。
- 来源为 Daemon 的 `CODEX_HOME` 或 `~/.codex`。登录仅链接本机用户独占的 `0600` 常规文件 `auth.json`，不会替换已有独立登录。凭据可由工具更新。仅有钥匙串登录时请使用独立登录。新进程沿用角色专用的 `sessions/`，拒绝指向个人历史的目录链接。
- 本机解析 `config.json` 和 `config.toml`，同名取 TOML。仅继承模型、推理、输出风格等偏好。可读取 `instructions.md`、`developer_instructions` 和家目录内的 Markdown 指令引用。忽略信任、审批、钩子和未批准的服务。已有手写配置不被覆盖。
- 技能先查个人 Codex 的 `skills/`，再查 `~/.agents/skills/`。仅链接带非空 `SKILL.md` 的可见目录。Connie 预留 `collab`，角色目录的同名技能优先。每次准备新进程时核对本地清单，清理过期链接，保留源目录。不要在共享实例启用未经审阅的技能和服务。
- MCP 仅为授权的可写 app-server 会话启用。按名称合并本机服务与 `config/router-mcp.toml` 或 `config/worker-mcp.toml` 的 `[mcp_servers.<名称>]`，同名优先用角色配置。空覆盖表保留选中的服务，`enabled = false` 排除同名项。服务配置写入角色私有配置，启动时检查生效的服务名称。app-server 默认关闭原生自动记忆读写和原生多 Agent。
- 保存后会重新探测，后续启动或恢复的进程按新设置运行。已运行的进程可能保留原凭据和连接。如需立即停止所有既有访问，先停止实例再修改配置。

### Router 和 Worker 的执行权限

| 会话 | 可以执行的操作 |
| --- | --- |
| Router（`app-server`） | 可使用本机 Shell。默认可写目录为自己的 `router-work/<session_id>`。允许访问本机回环地址、内网和公网，通过 Connie CLI 向本机 Daemon 提交协作请求。创建或恢复线程时通过 `developerInstructions` 传入协作规则，会话也可以读取已安装的 Skill。 |
| Router 经审批启动的 Worker（`app-server`） | 可使用本机 Shell 和出站网络，写入限于审批绑定的工作目录。会话恢复后沿用该目录，Daemon 仍按原授权认领并运行任务。 |
| 通过 `connie session open` 打开的受控会话和 Router（`exec`） | 在只读沙箱中运行，关闭 Shell 工具、Skill 和沙箱网络。 |

受管会话默认关闭 MCP，并关闭网页搜索、统一执行工具、Hooks、Apps、远程插件和工具推荐。Codex 通过标准输入输出调用原生协作工具，由 Daemon 访问 Server。app-server Router 也通过 shell 中的 Connie CLI 请求 Daemon 收发与确认消息。短时 Server 凭据由 Daemon 持有。宿主在启动和恢复线程时校验各会话的沙箱模式、出站网络和可写目录。Worker 的 Connie 工具继续使用成员或任务凭据，通过 Daemon 访问收件箱和报告接口。详见 [主要技术决策](decisions.md#主要技术决策)。

app-server Router 和本机受管工作台的后台 Worker 使用 `on-request`。只读会话和 exec Router 使用 `never`。本地宿主在 Router 的活跃绑定上保存待审批的 Shell 命令、工作目录和一次性审批 ID。本机工作台可在会话流中拒绝、批准本次，或批准本次并开启本会话始终批准。宿主校验项目与待审批 ID 后消费请求。两分钟未确认会超时，回合结束或中断会取消当前请求。

本机 Router 的提示词要求在任务明确、命令需要沙箱外权限时主动发起审批。Server 校验派发的任务范围属于项目范围。Router 自身可为具体 Shell 命令申请范围外的操作。

本会话始终批准只保存在当前活跃 Router 绑定的内存中，跨回合生效。用户可在项目的「设置」页恢复逐次审批。Router 绑定关闭、替换或 Daemon 重启后，权限回到逐次审批。宿主仍在每次申请时核对当前线程、回合和审批类型，并逐次向 Codex 返回批准结果。批准与开启持续权限均需 Daemon 验证通行密钥。详见[本机审批与通行密钥](decisions.md#本机审批与通行密钥)。

#### Worker 命令审批

Router 经审批启动的后台 Worker 在执行受管任务时，可以通过原生 Shell 工具申请在沙箱外执行。Daemon 核对会话、任务、线程和回合，在内存中保留这条命令，并将审批引用作为私有消息写入 Router 收件箱。该消息只包含审批引用和任务身份，命令正文通过本机宿主提供给 Router 审查回合。启动指令说明默认可写目录和命令审批的关系。

Router 可拒绝明显偏离任务的命令，或转交用户。审查回合的决定绑定原审批 ID。审查超过 20 秒，或暂时无法提交给 Router，Daemon 将同一请求显示在工作台会话里，由用户拒绝、批准本次，或批准本次并启用该 Worker 会话的始终批准。任务中断、回合结束、连接关闭或两分钟超时会使待处理申请失效。

Worker 的始终批准仅保存在当前受管会话的内存中，对同一成员绑定的后续任务生效。Daemon 每次都核验原生回合，并向 Server 确认任务认领和成员绑定有效，然后将当次结果返回宿主。核验通过的命令直接放行。用户可在项目「设置」中撤销，成员绑定变更、关闭会话或重启 Daemon 也会使授权失效。

单个 Daemon 最多维护 48 个受控 Worker 绑定。这些会话由 `Runtime.Launch` 在后台创建，供 Router 派发任务（`visible=false`、`intervenable=false`、`delegate=true`）。CLI 请求 `--intervene` 会收到 `409 not_intervenable`。终端发现与接管逻辑目前只用于测试路径，入口见 [CLI 内部诊断](cli.md#隐藏内部诊断仅测试覆盖与兼容入口)。

### 会话如何运行并回传结果

**`app-server`** 通过标准输入输出持续与 Daemon 通信，使用逐行 JSON-RPC 2.0。Daemon 先完成握手（`initialize`、`initialized`），再通过 `config/read` 检查实际生效的权限，然后创建或接回 Codex 线程。新建线程时，Daemon 注册该角色可用的工具。

- Router 可以查询空间、成员和事件（`space`、`workers`、`log`），也可以申请启动 Worker、派发、调整、取消任务及结束项目（`spawn`、`dispatch`、`steer`、`cancel`、`finish`）。
- Router 的 `log` 每次返回一页，`has_more` 为真时可将 `next_after` 作为下一页的 `after` 参数。单条事件正文过大时返回游标和类型，可用 CLI 按游标读取详情。旧线程仍可用零参数读取第一页，再用 CLI 翻页。
- Worker 可以读取上下文和收件箱、提问、汇报结果和列出工作区文件（`context`、`inbox`、`ask`、`report`、`workspace_list`）。新线程的只读 `collab` 工具从内置技能返回受控 Worker 指南，无需开启 Shell 或个人技能。

一个会话同一时间只运行一轮。运行超过 10 分钟时，宿主尝试中断该轮。Worker 收到线程和轮次 ID 均匹配的 `turn/completed` 后，将终态与结果摘要写入 `CollabHost`，供 Daemon 上报。成功任务没有显式摘要时，使用该轮最终回答。回答超过 64 KiB 时保留可读的 UTF-8 文本并附上截断提示。Router 成功处理用户消息后，Daemon 会异步把最终回复写回工作台会话。详见[最终回复写回流程](architecture.md#pmo-最终回复写回流程)。

JSON-RPC 单帧上限为 1 MiB，最多 16 个并发出站调用，每次调用的默认超时为 15 秒。Daemon 在通知入队前按需订阅。后台 Worker 的通知只保留最终回答和回合终态。Router 回复捕获和终端显示可继续接收所需的文本流。命令审批和协作工具调用由单独的 JSON-RPC 请求处理，线程接入由对应的创建或恢复响应确认。本地适配器忽略 Shell 输出片段等未订阅的通知。

带图的 PMO 轮次由宿主在私有 Codex 目录写入临时图片。原生 `turn/start.input` 按序加入 `{"type":"localImage","path":"..."}`，有文字时先发送文字条目。仅图片时省略文字条目。Exec 宿主通过 `--image=<path>` 传入图片。轮次失败、结束或关闭绑定时清理临时文件。

**`exec`** 仅供 Router 通过 `--router-backend exec` 选用。每一轮单独执行 `codex exec --json`，已有线程使用 `codex exec resume --json <thread_id>`。带图时每张传入一个 `--image=<path>`，进程退出后清理临时文件。Daemon 从最后一条 `agent_message` 解析一个 JSON 工具调用并代为执行。这个后端只支持该工具调用流程，工作台会话的自然语言回复由 `app-server` 写回。
