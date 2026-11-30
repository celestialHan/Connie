# Daemon、CLI 与宿主模块设计

本文说明本机执行与控制域（`server/internal/daemon/`、`host/`、`codexrpc/`、`control/`、`lifecycle/`、`cli/`、`privatefs/`、`process/`、`diag/` 及 `scripts/`）在当前代码中的设计。整体架构与核心流程图见 [architecture.md](architecture.md)，服务端协议细节见 [server.md](server.md)，本机 SQLite 与文件结构见 [storage.md](storage.md)。

## 模块职责与私有目录边界

本机侧所有能力均编译在同一 `connie` 可执行文件内，按运行期职责分为四层：

1. **受管生命周期与 CLI（`cli`、`lifecycle`）**：管理本机 `server` 与 `daemon` 子进程的冷启动、身份核验、优雅停机、健康诊断、日志读取，以及面向用户、Router、受控/自主 Worker 的命令行协作入口。
2. **本机控制通道（`control`）**：基于私有 Unix Domain Socket 提供带 Bearer 鉴权的单跳 HTTP 控制 RPC，连接短生命周期 CLI 与常驻 Daemon。
3. **协作守护进程（`daemon`、`localstore`）**：以 500 ms 周期向 Server 拉取工作页、维护本机 SQLite WAL 状态与出站重试队列（Outbox）、签发与缓存短时角色凭据、协调崩溃/重启后的状态对账恢复，并桥接自主协作会话。
4. **Codex 宿主运行时（`host`、`codexrpc`）**：校验本机 Codex CLI 版本、登录态与只读无审批安全策略，在隔离家目录中驱动 Router（`app-server` stdio JSON-RPC 或 `exec`）与后台受控 Worker（`app-server` stdio JSON-RPC），拦截模型工具调用并转发给 Daemon。

### `$CONNIE_HOME` 目录与私有文件约束

本机根目录由环境变量 `CONNIE_HOME` 指定，未设置时默认为 `~/.connie`。`lifecycle` 初始化时创建以下 `0700` 子目录：`run/`、`config/`、`data/`、`data/artifacts/`、`data/workspace/`、`logs/`、`router-home/`、`router-work/`、`worker-home/`，按需创建 `skills/collab/` 与 `sessions/<daemon_id>/<session_id>/`。

`server/internal/privatefs/` 对所有本机私有目录与文件实施统一安全校验：
- **目录校验（`CheckDirectory`）**：目录须归属当前 UID、权限精确为 `0700`、无 `setuid`/`setgid`/`sticky` 位，且 `EvalSymlinks` 解析路径与原路径完全一致（禁止任何符号链接分量）。
- **文件打开与原子写入（`Open`、`Write`、`Lock`）**：以 `O_NOFOLLOW | O_CLOEXEC | O_NONBLOCK` 打开描述符后经 `fstat` 验证必须为归属当前 UID、硬链接数为 `1`、权限为 `0600` 的普通文件；写入时先在同目录创建 `.connie-*` 临时文件、`fsync` 文件、`rename` 原子替换，再 `fsync` 父目录；跨进程互斥锁使用非阻塞 `flock(LOCK_EX | LOCK_NB)`。

## 受管生命周期、安装与诊断

### 发行打包与安装脚本

- `scripts/build-release.sh` 以 `CGO_ENABLED=0` 构建指定平台（`linux/amd64`、`linux/arm64`、`darwin/amd64`、`darwin/arm64`）的静态归档 `connie-<version>-<os>-<arch>.tar.gz`，归档内固定包含 `connie`、`release.json` 与内部清单 `SHA256SUMS`。
- `scripts/install.sh` 从 GitHub Releases（可通过 `CONNIE_VERSION`、`CONNIE_REPO`、`CONNIE_RELEASE_BASE_URL` 覆盖，测试可设 `CONNIE_ALLOW_INSECURE_LOOPBACK=1`）下载 `SHA256SUMS.txt` 与对应归档，逐层校验归档 SHA-256、归档成员列表、内部 `SHA256SUMS` 与目标平台元数据后，通过 `.lock` 目录互斥锁原子安装至 `${CONNIE_HOME:-~/.connie}/bin/<version>/connie`。
- `scripts/install.ps1` 在 Windows 上校验存在 `wsl.exe` 后，通过 `WSLENV` 透传下载环境变量并在默认 WSL 2 Linux 发行版内执行 `install.sh`。

### 实例启停与门禁协议（`connie up` / `connie stop`）

`lifecycle.Instance.Up` 在 `run/lifecycle.lock` 独占锁内执行：

1. **引导配置与 Skill 安装**：
   - 若 `config/identity.json` 不存在（且 `config/server.json` 亦不存在），生成随机 64 位十六进制 `user` 与 `control` 密钥及 `local-<24hex>` 的 `daemon_id`；随后生成默认 `config/server.json`（`mock: false`，注册 `local-user` 与 `local-controller`，初始授权范围为 `$CONNIE_HOME/data/workspace` 下的 `edit` 动作）。
   - 除非传入 `--no-skill-sync`，`InstallSkill` 将内置模板写入 `$CONNIE_HOME/skills/collab/SKILL.md`。若该文件已存在且内容被用户修改，未传 `--force-skill`（或 `skill install --force`）时直接报错拒绝覆盖。
2. **端口、模式与后端一致性约束**：首次启动默认 `port=8787`、`host_mode="real"`、`backend="app-server"`。若已有存活组件且请求了不同 `--port` 或 `--router-backend`，或受管状态已绑定另一 `host_mode`（`real` 与 `--mock` 共用同一 `CONNIE_HOME`，不支持在已有受管状态上直接切换模式），`Up` 拒绝启动。`--no-open` 为兼容保留的布尔参数，当前代码不执行自动打开浏览器操作。
3. **两阶段门禁拉起与失败回滚**：
   - 先探测已有 Server（`GET /healthz` HMAC 挑战与 `config/server.json` SHA-256 一致性）；若未运行且非 `daemon start`（`DaemonOnly`），以独立会话（`Setsid=true`）和受限环境变量白名单拉起 `connie server`，采集内核进程身份（Linux 拼接 `boot_id:starttime:sha256(cmdline)`，macOS 取 `ps` 启动时间与命令行的 SHA-256）写入 `run/instance.json`，再向子进程 `stdin` 写入 `0x01` 解除启动门禁，轮询就绪最长 `25s`。
   - 再通过 Unix Socket `d-<daemon_generation[:12]>.sock` 探测 Daemon；若未就绪且无同名存活进程，同样以门禁协议拉起 `connie daemon run --managed` 并轮询 `status.ready == true` 最长 `25s`。若本次新拉起了 Server 但 Daemon 启动失败，自动向新 Server 发送停机指令并清理清单中的 Server 记录。
   - 若传入 `--foreground`，`connie up` 输出就绪状态后阻塞等待 `SIGINT`/`SIGTERM`，收到信号后调用 `StopStarted` 仅停止本次调用新拉起的组件代次。
4. **认证停机与信号辅助工具**：
   - `connie stop [--component server|daemon|all]`（及 `daemon stop`）在 `lifecycle.lock` 内先经 Unix Socket 向 Daemon 发送 `{"op":"shutdown"}` 并核对返回的 `instance` 代次，等待套接字消失且进程退出（5s 超时）；再向 Server 发送 `POST /_connie/shutdown` HMAC 停机请求并等待进程退出（10s 超时），最后更新 `run/instance.json`（保留数据库与配置）。当清单中无受管 Daemon 记录但存在非受管默认套接字 `run/control.sock` 时，也会经鉴权发送 `shutdown`。
   - 独立的进程信号工具 `connie --signal-managed <pid,boot:start,cmd_hash,SIGNAL[,arg]>` 与 `connie --check-pidfd <arg>` 由 `server/internal/process/` 实现：在 Linux 上通过 `pidfd_open` + `/proc/<pid>` 二次核对进程身份与命令行哈希后调用 `pidfd_send_signal`（仅允许 `SIGTERM`/`SIGKILL`）；macOS 实现固定返回不支持码（`5` / `3`）。主代码 `Instance.Stop` 仅走认证控制通道，不自动调用信号降级。

### 状态查询、健康诊断与日志白名单

- **`connie status` 与 `daemon status`**：校验 Server `/healthz` HMAC 挑战与 Daemon IPC `status`，汇总返回 `running`、`degraded`（当 `host.state == "degraded"`）、`unhealthy` 或 `stopped`（`connie status` 在 `stopped` 时退出码为 `6`）。支持 `--watch`（每秒刷新）、`--worker <id>`（查询受控 Worker 存活、可见性与可介入状态）及 `--worker <id> --intervene`（请求接管可介入会话）。
- **`connie doctor`**：依次校验 `$CONNIE_HOME` 与 `$CONNIE_HOME/data` 私有目录权限、对已存在的 `data/server.db` 与 `data/daemon.db` 执行只读 `PRAGMA quick_check(1)` 及附属 `-wal`/`-shm`/`-journal` 权限检查（`localstore.Check`），并在 `data/` 下创建临时 SQLite 库探测写能力（`localstore.ProbeWrite`）；若实例已配置端口，同时附带 `Instance.Status` 实时探针结果。
- **日志轮转与字段白名单（`connie logs`）**：
  - 受管 Server 与 Daemon 通过 `diag.ManagedLog` 将 JSON 日志写入 `$CONNIE_HOME/logs/server.log` 与 `daemon.log`（权限 `0600`），单文件超过 `1 MiB` 时原子重命名为 `.1` 保留一代历史。
  - `connie logs [--component all|server|daemon] [--tail N] [--follow] [--json]` 读取 `.1` 与当前日志（单文件读取上限 `4 MiB`），按 `lifecycle/logs.go` 中的严格白名单过滤：仅透传合规的 `time`、`level`、允许枚举内的 `event`/`operation`/`stage`/`result`/`reason`、安全整数 `elapsed_ms`/`event_seq`，以及 `sha256:` 格式的 `task_id_hash` 与 `message_id_hash`，其余字段一律丢弃。

## 本机控制通道与 CLI 协作入口

### Unix Socket 控制协议（`control`）

Daemon 在 `$CONNIE_HOME/run/d-<gen[:12]>.sock`（直接运行 `connie daemon run` 默认 `run/control.sock`）创建权限为 `0600` 的 Unix Socket，仅接受 `POST /control`、`Content-Type: application/json`、请求与响应体均不超过 `16 KiB` 且 `Authorization: Bearer <identity.User>` 常量时间比对通过的请求。客户端拨号前先用 `CheckSocket` 核对父目录与套接字属主及 `0600` 权限，连接未建立的错误封装为 `DialError` 以证明请求从未送达 Daemon。

Daemon 控制入口支持以下 `op`：
- 管理与用户类：`status`、`shutdown`、`approvals`（代理查询 `/v1/collab/approvals`）、`open_session`（在指定工作目录后台拉起受控 Codex Worker 并写入 `LocalSession`）、`worker_status`、`intervene`。
- 受控会话类：`start_controlled`、`attach`、`controlled_context`、`controlled_question`、`detach_controlled`。
- 自主会话类：`start_cooperative`、`attach_cooperative`、`member_credential`、`claim_cooperative`、`task_credential`。

### CLI 命令分流、制品安全校验与退出码

`server/internal/cli/` 根据命令角色（`user`、`router`、`worker`）与运行环境分流：
- `attach`、`collab start`、`inbox`、`claim`，以及未显式提供 `CONNIE_WORKER_TOKEN` 但带有 `--session` 或环境变量 `CONNIE_SESSION_ID` 的 `worker` 命令，统一经本地会话绑定与 Daemon Unix Socket 执行（`localSession`）。
- 显式提供 `CONNIE_<ROLE>_TOKEN`（可配合 `CONNIE_SERVER`、`CONNIE_SESSION` JSON、`CONNIE_SPACE_ID`、`CONNIE_TASK_ID`、`CONNIE_WORKER_ID`）的角色命令，以及读取 `$CONNIE_HOME/user.json`（或回退本机受管 `identity.User`）的 `user` 命令（`login`、`approvals list|approve|reject`），直接通过 `daemon.HTTP` 请求 Server `/v1/collab/*`，输出前经 `scrub` 递归移除 `token`、`approval_ticket`、`attach_proof`、`lease` 键并遮蔽 Bearer 串。
- **`artifact add` 路径与硬链接拦截（`cli/artifact.go`）**：读取普通文件（`<= 32 MiB`、`O_NOFOLLOW`）并二次 `fstat` 核对同一 inode 后，计算全文 SHA-256 作为 `artifact_id` 与 `hash`，依次执行 `POST .../artifacts` 与 `PUT .../artifacts/{id}`。上传前强制拦截 `$CONNIE_HOME` 下的 `config/`、`sessions/`、`router-home/`、`worker-home/` 子树、已知敏感文件名（`user.json`、`identity.json`、`server.json`、`instance.json`、`auth.json`、`daemon-token` 等）以及 `~/.codex/auth.json`，并通过 `os.SameFile` 阻止通过硬链接别名泄露上述凭据文件。
- **CLI 退出码**：`0` 成功（含 `degraded` 状态）、`1` `connie server` 运行失败、`2` 命令行选项或未知子命令错误、`3` 配置/依赖/IPC/服务端请求失败、`4` 本机文件锁或 SQLite 锁占用（`privatefs.ErrLocked` / `--check-sqlite` 锁冲突）、`5` 内部辅助命令检测到 SQLite 损坏或信号目标身份不匹配、`6` `connie status` 检测到受管实例处于 `stopped`。

## Daemon 主循环：扫描、对账恢复、工作处理与出站队列

`Daemon.Run` 获取 `run/go-daemon.lock` 后打开 `data/daemon.db`，创建禁用代理与压缩的 `HTTP` 客户端（15s 超时），装配 `host.Runtime`，并每 `500 ms` 执行一次互斥的 `Daemon.Cycle`：

1. **能力声明**：当 `ready == false` 时，探测 `Host.Probe()` 并向 `POST /v1/collab/daemons/{id}/capabilities` 申报 `ws_wakeup=false`、`http_fallback=true`、`tools=["codex"]`、`host_mode` 及当前宿主的 `resume`、`orphan_reconcile`、`background_spawn`、`visible_spawn`、`bind_existing`、`input_busy`、`exclusive_turn`、`steer_supported` 能力。
2. **分页扫描（`scan`）**：读取 `CollabOutbox["cursor"]` 中的上次完整 `checkpoint` 与绑定身份（校验 `daemon_id` 与 `origin` 未串库），从 `?after=<checkpoint>` 开始逐页拉取 `/work`，展开并校验所有 `detail_cursor` 大对象分块。若响应中的 `server_epoch` 与内存记录不同，立即清空 Daemon 内存凭据缓存并调用 `Host.InvalidateCredentials()` 清空宿主绑定中的旧 token。每页原子写入 `CollabInbox`、`LocalClaimRecovery` 与 `CollabOutbox["cursor"]`（仅最后一页 `scan_complete=true` 时推进 `checkpoint`）。
3. **跨端对账恢复（`recover`）**：见下节。
4. **出站队列冲刷（`flush`）**：在任务结算与新工作处理前后各执行一次。
5. **受控任务完成结算（`completeTasks`）**：扫描 `CollabQueue` 中未完成条目，从宿主或 `CollabHost` 读取已验证的原生终态证据（`succeeded` | `failed` | `cancelled`），记录 `ObserveCompletion` / `ObserveStoppedWithoutResult`，将 `stopped`（或 `unknown` 状态下的 `reconcile`）事件推入 Outbox；若有模型 `summary`，申请该任务专属 `worker` 凭据向 `/reports` 幂等提交 `result`；待 `LocalEvent` 确认服务端已接收停止事件后，调用 `Host.Release` 释放 Worker 预留并标记 `ConfirmRelease` 与队列 `completed`。
6. **运行中凭据刷新（`refreshPending`）**：为处于 `running` 且经宿主核验存活的 `CollabRouter` 与 `CollabQueue` 条目申请或续期（提前 1 分钟）短时角色凭据，并通过 `Host.Refresh` 注入宿主绑定。
7. **收件箱工作处理（`process`）** 与尾轮 **`flush`**，全部成功后将 `ready` 置为 `true`。

### 对账恢复与出站队列

- **恢复排序与不盲目重启原则**：`recover` 将本轮扫描返回的活动认领按「`task`/`spawn` 在前、`wake`（Router）在后」稳定排序，满足服务端先消除 `unknown` 任务再结算 Router 的前置约束：
  - 若 `CollabQueue` 处于 `claiming`（证明 `Host.Start` 从未被调用），先释放本地预留，若受控 Worker 仍有效挂载且未取消则保留 `claiming` 供后续用原请求 ID 重试认领，否则直接生成 `kind=failed`（`not_started=true`）结案。
  - 对已越过 `claiming` 的认领调用 `Host.Reconcile`：若宿主证实仍在运行且服务端认领处于 `unknown`（且未要求 `rewake`），将带当前 `server_epoch` 的 `reconcile(state=running)` 入队并标记 `CredentialPending=true`；若证实 Router 已停止，入队 `stopped(verified=true)`；若缺少原生证据（如 Daemon 重启后内存 RPC 已断开且无终态落盘事实），仅将本机与服务端状态置为 `unknown`，绝不重新调用宿主启动轮次。
  - 扫描结束后比对本机表：对于本轮完整扫描中未再出现、且 `controller_grant` 与当前 Daemon 控制凭据摘要一致的本地活跃 `CollabRouter` 记录，判定空间已在服务端结案，调用 `finishRouter` 将本机状态置为 `completed` 并异步退休 Router 进程（释放每 Daemon 最多 3 个活跃 Router 的本地容量）。
- **有序出站队列（`ReadyOutbox` 与 `flush`）**：Outbox 按交付键 `COALESCE(claim_id, work_id, id)` 分组，每次仅取每组最早的一条未隔离记录（单批上限 24 条），保证同一认领序号严格保序而不同认领互不阻塞。发送成功后在同一本地事务内写入 `LocalEvent` 水位并删除 Outbox 记录；暂时性错误按指数退避（`500ms * 2^attempts`，封顶 `30s`，并遵守服务端 `Retry-After`）重试；遇到 `400`/`403`/`404`/`410`/`413`/`422` 或除 `not_ready`/`sequence_gap` 外的确定性 `409` 时，将记录标记为 `state="quarantined"` 隔离保留，同时向 `LocalDiagnostic` 写入退避/隔离诊断摘要。

### 工作处理与消息投递

`process` 遍历 `CollabInbox` 中归属本 Daemon 的条目：
- **`wake`（非 `notification_only`）**：检查宿主具备 `Resume` 且本地未完成 `CollabRouter` 数 `< 3`，调用 `POST /claims` 认领，保存 `CollabRouter(starting)`，获取 `router` 凭据调用 `Host.StartRouter`，成功后入队 `started` 事件，并在真实 `app-server` 模式下立即冲刷 Outbox 后通过 `Host.Input` 发送首轮协调提示。
- **`spawn`**：要求宿主具备 `BackgroundSpawn`、目录在 `Workspace` 内且本地复算 `CollabSpawnBinding` 一致；依次认领、调用 `/spawns/{id}/consume` 消费票据并落盘 `CollabLaunch(starting)`，调用 `Host.Launch` 后台拉起无窗 Worker（若返回 `visible=true` 或 `intervenable=true` 视为异常置为 `unknown`），入队 `started` 并冲刷后调用 `attachment` 挂载至空间，最后入队 `bound`。
- **`task`**：校验受控 Worker 已挂载且目录合法，调用 `Host.Reserve` 独占预留会话并落盘 `CollabQueue(claiming)`（若后续认领前返回则自动 `Release`）；向 Server 认领并签发任务凭据，**先将 `CollabQueue` 持久化为 `starting` 再调用 `Host.Start`**，拿到 `turn_id` 后入队 `started`（失败则入队 `unknown`）。
- **`cancel`**：在 `CollabQueue` 锁存 `cancel_requested=true`；若任务正处于 `running` 且有 `turn_id`，调用 `Host.Interrupt` 发送中断并入队一次 `cancel_ack`。
- **投递类工作项（`steer`、`message`、`reply`、`result_available`、`question` 及 `notification_only` 的 `wake`）**：在调用 `Host.Steer` 或 `Host.Input` 前，**先将 `CollabInbox` 条目的 `delivery_state` 落盘为 `"dispatching"`**。若进程在调用期间崩溃，下一轮循环见到 `"dispatching"` 会直接生成 `delivery_state="unknown"`（`delivery_reason="host_unconfirmed"`）回执而不会重复注入输入；若宿主返回 `ErrBusy`，则退回 `"queued"` 待下一轮重试；成功、不支持或被拒绝分别生成 `delivered`、`unsupported` 或 `failed` 回执入队 Outbox。

## 已有会话自主协作链路

自主会话由 CLI（`cli/session.go`）在会话级文件锁 `$CONNIE_HOME/sessions/<daemon_id>/<session_id>/lock` 保护下读写 `binding.json`，并通过 Daemon 控制套接字完成受控操作：

1. **会话初始化与登记**：未传 `--session`（且未设 `CONNIE_SESSION_ID`）时自动生成 `cs_<32hex>` 会话 ID 与 64 位十六进制随机登记密钥 `registration`，先以 `pending_attach` 落盘 `binding.json`，再经 IPC 调用 `start_cooperative` 或 `attach_cooperative`。Daemon 仅向 Server 发送 `SHA256(registration)`，并在 `daemon.db` 的 `LocalSession` 表保存 `cooperative:<session_id>` 元数据。若本地已有同会话的旧登记摘要，Daemon 先调 `/cooperative-membership` 确认旧绑定已 `detached` 才允许新登记。
2. **认领崩溃保护与结果分类**：CLI 执行 `connie claim <task_id>` 前先将 `pending_claim` 与 `claim_request` 落盘 `binding.json`，再经 IPC 调用 `claim_cooperative`。Daemon 先执行两次 `/cooperative-prepare` 校验本地工作目录真实存在且位于任务 `scope` 与 Daemon `grant` 内，再以成员凭据调用 `/claims`（若遇认证失效自动刷新重试一次）。IPC 失败时，Daemon 通过 `claim_outcome` 明确区分 `not_sent`（请求未发出，CLI 可安全清除 `pending_claim`）、`rejected`（服务端返回结构化业务拒绝，CLI 清除 `pending_claim`）与 `unknown`（网络超时或无错误码网关拦截，CLI 保留原 `pending_claim` 与 `claim_request` 供幂等重放）。
3. **报告幂等重放与按需续签**：CLI 执行 `connie report` 前先组装带序号的请求体存入 `binding.json` 的 `pending_report`（终态报告自动构造 `source="self_report"`、`work_finished=true` 证据），收到服务端确认且 `last_seq >= seq` 后才清空 `pending_report` 并推进本地 `seq`。CLI 自身不落盘角色 Bearer 凭据，每次请求先向 Daemon IPC 获取凭据；若 Server 返回 `401` 或带 `X-Connie-Credential-Stale: true` 的 `403`，CLI 自动以 `refresh=true` 经 Daemon 向当前 Server 重签凭据并用原请求体与 `request_id` 重试一次。

## Codex 宿主运行时与 JSON-RPC 适配

### 隔离探测与只读安全策略（`host.New`）

- **`mock` 模式**：直接返回 `state="ready"`、`backend="mock"`、`resume=true`，在内存模拟线程与投递回执，不访问外部二进制。
- **`real` 模式**：解析 `CONNIE_CODEX_BIN`（默认 `codex`）真实路径并锁定启动时的文件 inode、大小与修改时间（后续每次派发命令均重验 `os.SameFile`、大小与 `ModTime`）；通过 `safeHome` 强制要求隔离家目录（`router-home` / `worker-home`）为 `0700` 私有目录、不得等于或位于用户默认 `~/.codex` 下，且内部 `auth.json`/`config.toml` 无组或其他人权限、硬链接数为 `1`；子进程将 `HOME`、`CODEX_HOME`、`XDG_CONFIG_HOME`、`XDG_DATA_HOME`、`XDG_STATE_HOME` 全部指向隔离家目录，仅透传 `PATH`、`LANG`、`LC_ALL`、`LC_CTYPE`、`TERM`。
- **版本、登录与策略核验**：依次校验 `codex --version`（要求正式版 `>= 0.165.0`，拒绝 `0.165.0` 预发布号）、`codex login status` 已登录，以及强制安全策略参数（`approval_policy="never"`、`sandbox_mode="read-only"`、`web_search="disabled"`、`mcp_servers={}`，并关闭 `shell_tool`、`unified_exec`、`hooks`、`skills`、`apps`、`remote_plugin`、`tool_suggest`）。任一环节未就绪时宿主保持 `state="degraded"` 并记录具体 `reason`（如 `codex_missing`、`version_below_minimum`、`isolated_home_not_logged_in` 等），不中断 Server 与 Daemon 核心进程启动。

### 双后端适配与动态工具桥接

- **`app-server` 后端（Router 默认后端及受控 Worker 唯一后端）**：
  - `codexrpc.Client` 启动 `codex app-server --listen stdio://`，通过按行分隔的 JSON-RPC 2.0 帧通信（单帧上限 `1 MiB`，出站并发槽 `16` 个、单次调用超时 `15s`，反向工具调用工作协程 `4` 个）。
  - 每次建连依次执行 `initialize`（校验 `codexHome` 与 `userAgent` 版本）、`initialized` 通知、`config/read`（二次回读确认 `never` 审批、`read-only` 沙箱、禁用联网与全部高危特性）及 `thread/start`（再次校验返回的 `cwd`、`approvalPolicy="never"`、`sandbox.type="readOnly"` 与 `networkAccess=false`），并在 `thread/start` 中注入窄职责动态工具定义：
    - **Router 动态工具**：`space`、`workers`、`log`、`spawn`、`dispatch`、`steer`、`cancel`、`reply`、`finish`。
    - **Worker 动态工具**：`context`、`ask`、`report`（将 `summary` 存入当前绑定内存，待轮次自然结束时落盘）、`workspace_list`（在 Daemon 进程内读取批准工作目录下最多 100 个普通文件名）。
  - 轮次执行通过 `turn/start` 发起，单绑定严格排他（活跃或启动中返回 `ErrBusy`），并设置 `10 分钟` 看门狗定时器（超时先尝试 `turn/interrupt`，失败则关闭 RPC 连接）。仅当收到匹配 `threadId` 与 `turnId` 的原生 `turn/completed` 通知时，才将任务终态与 `summary` 先写入 `CollabHost`（`hostFacts.Save`），落盘成功后再暴露给 Daemon（落盘失败降级为 `unknown`）。
- **`exec` 后端（仅 Router 可选 `--router-backend exec`）**：探测 `codex exec` 与 `codex exec resume` 支持 `--json`、`--ignore-user-config`、`--ignore-rules` 及只读策略后，每轮启动一次性 `codex exec`（首轮新建、后续传 `resume <thread_id>`），解析 JSON 事件流中的 `thread.started`、`turn.started`、`item.completed` 与 `turn.completed`，从最终 `agent_message` 解析单个 `{operation, arguments}` JSON 对象回调 `hostTool`。
- **受控 Worker 容量与终端代码说明**：
  - `Runtime.EnableWorker` 在真实模式下初始化独立的 `worker` 子运行时（最多同时保留 `48` 个会话/认领绑定），就绪后打开 `BackgroundSpawn`、`BindExisting`、`InputBusy`、`Exclusive` 与 `Steer` 能力，`Visible` 固定保持 `false`。
  - 主代码中 `Runtime.Launch` 固定传入空的终端启动器（`launchWorker(ctx, s, nil)`），因此所有经 `open_session` 或批准 `spawn` 拉起的受控 Worker 均为纯后台无窗会话（`visible=false`、`intervenable=false`、`delegate=true`），对其执行 `status --worker <id> --intervene` 会返回 `409 not_intervenable`。
  - `server/internal/host/terminal.go` 中另保留了终端发现函数 `findTerminal`（macOS AppleScript Terminal/iTerm2、Linux 图形终端与 `tmux`）、子命令入口 `connie worker-terminal <sock>`（`RunTerminal`）及终端交互命令（`/delegate`、`/takeover`、`start <goal>`、`say <prompt>`、`quit`）与 `Takeover` 方法；目前主代码未向 `launchWorker` 注入非空终端启动器，终端会话拉起与关闭竞态仅在单元测试 `server/internal/host/host_test.go` 中直接覆盖。
