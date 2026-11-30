# CLI 模块设计

本文基于当前源码（`server/cmd/connie/main.go`、`server/internal/cli/` 及所调用的 `internal/app/`、`internal/lifecycle/`、`internal/control/`、`internal/daemon/`、`internal/host/`）说明单二进制 `connie` 的命令行入口、分发与标志解析模型、输出与退出码约定、环境变量、角色分流与安全拦截，以及当前保留的全部子命令和内部隐藏入口。跨组件总图与核心流程见 [architecture.md](architecture.md)，受管生命周期实现、Unix Socket 控制协议、Daemon 主循环与宿主运行时见 [daemon.md](daemon.md)，协调服务端协议与启动门禁见 [server.md](server.md)，两端数据库与 `$CONNIE_HOME` 私有文件字段见 [storage.md](storage.md)。

## 入口、命令分发与组件边界

Connie 编译为单个零 CGO 的 Go 可执行文件 `connie`，唯一 `main` 函数位于 `server/cmd/connie/main.go`，直接以 `os.Exit(cli.Run(os.Args[1:]))` 移交分发。版本号默认 `dev`（`server/internal/cli/cli.go`），发行构建经 `scripts/build-release.sh` 通过 `-ldflags "-X connie/server/internal/cli.version=<version>"` 注入。

CLI **未使用** `cobra` 等第三方命令行框架，由 `server/internal/cli/` 内的自定义分发器与解析器组成（`cli.go`、`native.go`、`collaboration.go`、`session.go`、`artifact.go`、`logs.go`），按命令职责分别走向受管生命周期管理（`lifecycle`）、独立进程入口（`app.Run` / `daemon.Run`）、本机 Daemon Unix Socket 控制通道（`POST /control`）或 Server HTTP 协作接口（`/v1/collab/*`）：

```mermaid
flowchart TB
  subgraph Entry["单二进制入口与命令分发 (server/cmd/connie · internal/cli)"]
    MAIN["connie main -> cli.Run (--json 归一化 / 顶层分流)"]
    META["元命令与日志直达 (help / version / logs)"]
    NAT["native() 分发层 (二词拼接 / options() / emitNative)"]
    COLLAB["collaboration() 角色分流 (user / worker / router)"]
    SESS["localSession 本地会话 (binding.json / 三态 claim / 重放 report)"]
    ART["artifact.go 制品上传 (O_NOFOLLOW / 敏感路径拦截 / SHA-256)"]
    MAIN --> META
    MAIN --> NAT
    NAT --> COLLAB
    COLLAB --> SESS
    COLLAB --> ART
    SESS --> ART
  end

  subgraph ProcEntry["受管 / 独立进程与隐藏入口"]
    APP["app.Run (connie server [run] · 6 个隐藏诊断入口)"]
    DMNRUN["daemon.Run (connie daemon [run])"]
    TERM["host.RunTerminal (隐藏 worker-terminal，主路径未接入)"]
  end

  subgraph LocalState["本机生命周期与私有状态 ($CONNIE_HOME)"]
    LIFE["lifecycle (up / stop / status / doctor / ReadLogs / InstallSkill)"]
    FILES[("私有文件 (user.json / run/instance.json / config/identity.json / sessions/.../binding.json)")]
  end

  subgraph Targets["跨进程调用边界"]
    SOCK["Daemon Unix Socket (control.Call: POST /control, Bearer user)"]
    SHTTP["Server HTTP (/v1/collab/* · /healthz · /_connie/shutdown)"]
  end

  MAIN -- "server [run] / 6 个诊断参数" --> APP
  MAIN -- "worker-terminal" --> TERM
  META -- "logs -> ReadLogs" --> LIFE
  NAT -- "up / stop / status / doctor / daemon start·stop·status / skill install" --> LIFE
  NAT -- "daemon [run]" --> DMNRUN
  NAT -- "status --worker [--intervene]" --> SOCK
  LIFE --> FILES
  LIFE -- "HMAC /healthz 与 /_connie/shutdown" --> SHTTP
  LIFE -- "status 与 shutdown" --> SOCK
  COLLAB -- "读写 user.json / 读取 instance.json·identity.json" --> FILES
  COLLAB -- "session open (open_session)" --> SOCK
  COLLAB -- "user / router / 显式 Token worker (daemon.HTTP + scrub 脱敏)" --> SHTTP
  SESS -- "会话锁 / binding.json / 读取 identity.json" --> FILES
  SESS -- "受控操作 / 自主登记·认领·短时凭据" --> SOCK
  SESS -- "自主协作直连 (daemon.HTTP，401 或 Stale 403 续签重试)" --> SHTTP
  ART -- "两步 POST 元数据 + PUT 原始字节 (daemon.HTTP)" --> SHTTP
```

### 分发规则与标志解析差异

1. **全局 `--json` 前置归一化与帮助入口（`cli.go`）**：
   - 若首个参数为 `--json`，`cli.Run` 将其移除并在剩余参数非空时重新插入至索引 `1`（如 `connie --json status` 归一为 `connie status --json`；`connie --json daemon status` 归一为 `connie daemon --json status`，后续二词拼接会跳过 `--json`）。
   - 若归一化后参数为空（包括无参调用或仅传 `connie --json`），或首个参数为 `help`、`--help`、`-h`，向标准输出打印摘要帮助文本并返回退出码 `0`。该帮助文本仅为命令缩写清单，并未展开所有已实现二级命令（例如实现了 `collab log`、`collab finish`，帮助中仅列出 `collab`），也未列出隐藏内部入口。
   - 除顶层 `help`/`--help`/`-h` 与 `connie server -h/--help` 外，其余子命令均未提供独立 `--help` 开关，传入 `--help` 会被拒绝为 `invalid_options`（退出码 `2`）。
2. **顶层分流与二词子命令拼接（`cli.go`、`native.go`）**：
   - `cli.Run` 优先拦截 `worker-terminal`、`server`（可选剥离紧随的 `run`）、六个隐藏诊断参数（`--check-pidfd` 等）、`logs` 与 `version`。
   - 其余命令必须在 `localCommands` 白名单内才进入 `native()`，否则返回 `unknown_command`（退出码 `2`）。
   - 进入 `native()` 后，对 11 个复合前缀（`daemon`、`session`、`skill`、`approvals`、`collab`、`space`、`workers`、`worker`、`decision`、`artifact`、`artifacts`），先剔除 `--json` 后检查剩余首项是否不以 `-` 开头：若是则拼接为 `<前缀> <二级词>` 并从参数切片中删除该二级词；若前缀为 `daemon` 且无二级词（如 `connie daemon` 或 `connie daemon --mock`），默认映射为 `daemon run`；其余复合前缀缺位、前置其他标志或二级词未定义时落入 `collaboration()` 查找失败，返回 `invalid_options`（退出码 `2`）。
3. **三套标志解析器差异**：

| 解析器 | 覆盖命令 | 标志格式与约束 |
| --- | --- | --- |
| 自定义 `options()`（`native.go`） | `up`、`stop`、`status`、`doctor`、`skill install`、`daemon *` 及全部协作命令 | **仅接受长选项 `--name`（布尔）与 `--name value` / `--name=value`（字符串）**，不支持单横线短选项（非 `--` 开头参数均计入位置参数）；通用布尔 `--json` 始终允许；布尔开关**不接受** `--flag=value` 内联赋值；字符串值不可为空且后继不可为 `--*`；拒绝重复选项与未声明选项；支持 `--` 结束选项；位置参数个数必须精确匹配。特例：`context --watch` 由 `native()` 在调用 `collaboration()` 前通过精确匹配 `"--watch"` 拦截剔除。 |
| Go 标准库 `flag`（`logs.go`） | `logs` | 接受单横线与双横线（如 `-component` / `--component`、`--tail=50`）；通过统计 `-` 前缀参数数与 `flags.Visit` 数量比对拒绝重复传入同一标志；不接受任何位置参数；`--component` 仅允许 `all\|server\|daemon`（默认 `all`），`--tail` 范围 `0..100000`（默认 `100`）。 |
| Go 标准库 `flag`（`app/server.go`） | `server [run]` | 接受单横线与双横线；传入 `-h`/`--help` 打印 Go `flag` 用法至 stdout 并退出 `0`；缺必需参数或存在位置参数时记录结构化日志 `process.failed`（`reason="arguments"`）并以退出码 `1` 退出。 |

## 输出格式、退出码与环境变量

### 输出格式

- **`native()` 成功输出（`emitNative`，`native.go`）**：
  - 除 `daemon [run]` 外，均向 stdout 输出 JSON 对象，自动注入 `"schema_version": 1` 与 `"command": "<顶层命令名>"`（注意：二词命令如 `daemon status`、`collab start`、`approvals list` 写入的是顶层词 `"daemon"`、`"collab"`、`"approvals"`），并将缺省的 `"checks"`、`"warnings"`、`"errors"` 补全为空数组 `[]`。
  - 未传 `--json` 时采用 2 空格缩进美化 JSON；传入 `--json` 时输出单行紧凑 JSON。写入 stdout 失败且非 `EPIPE` 时向 stderr 输出 `output failed`。
  - 例外：`daemon` / `daemon run` 虽经 `native()` 分发，但运行期间不调用 `emitNative` 向 stdout 输出 JSON，结构化日志通过 `diag.ManagedLog` 写入 `$CONNIE_HOME/logs/daemon.log`，正常退出直接返回 `0`（仅在参数或运行失败时经 `failure()` 输出错误）。
  - 长驻/轮询输出：`up --foreground`（及 `daemon start --foreground`）在启动就绪后先输出一次 JSON，收到 `SIGINT`/`SIGTERM` 时再停机退出；`status`/`daemon status`/`doctor`/`context` 带 `--watch` 时每秒输出一帧 JSON，直至信号中断返回 `0` 或中途请求失败退出。
- **失败输出（`failure`，`cli.go`）**：
  - 若命令参数中含 `--json`，向 stdout 输出单行 JSON：`{"schema_version":1,"command":"<command>","state":"error","checks":[],"warnings":[],"errors":["<reason>"]}`。
  - 未含 `--json` 时仅向 stderr 输出 `<reason>\n`。
- **直达入口输出**：
  - `version`：纯文本 `<version>\n`；传 `--json` 输出单行 `{"schema_version":1,"version":"<version>"}`。
  - `logs`：快照模式（默认）带 `--json` 输出单行 `{"schema_version":1,"command":"logs","state":"logs","entries":[...],"checks":[],"warnings":[],"errors":[]}`，不带 `--json` 先输出首行 `logs logs` 再逐行输出单条日志 JSON；跟随模式（`--follow`）以 250 ms 轮询流式输出 NDJSON（带 `--json` 时为每条注入 `schema_version=1` 与 `command="logs"`）。字段过滤白名单见 [daemon.md](daemon.md#状态查询健康诊断与日志白名单)。
  - `server [run]`：默认向 stderr 输出 `log/slog` JSON 日志；当 `CONNIE_MANAGED_INSTANCE` 与 `CONNIE_MANAGED_LOG` 均非空时写入 `CONNIE_MANAGED_LOG` 指定路径（受管拉起时由 `lifecycle` 设为 `$CONNIE_HOME/logs/server.log`，见 [server.md](server.md#启动参数与受管门禁)）。
  - `--hold-lock <path>`：成功持锁后向 stdout 打印 `locked\n` 并等待 stdin 关闭；其余五个隐藏诊断入口无标准输出。

### 退出码与错误码提升

| 退出码 | 触发场景与说明 |
| --- | --- |
| `0` | 正常成功，包含 `help` / `version`、`connie status` 处于 `running`、`degraded` 或 `unhealthy`，以及 `--watch` / `--foreground` / `logs --follow` 收到 `SIGINT`/`SIGTERM` 正常结束。 |
| `1` | `connie server [run]`（`app.Run`）启动、监听、运行或关闭失败（或向六个隐藏诊断入口传入非 2 个参数导致回落到 `app.run` 参数校验失败）。不是 `cli.failure()` 的常规退出路径。 |
| `2` | 命令或参数非法：`unknown_command`、`invalid_options`，以及 `daemon run` 的 `invalid_socket`、`invalid_server`。 |
| `3` | 各类运行时、环境、配置、IPC 或 HTTP 请求失败（默认 `unavailable`，或 `invalid_home`、`home_unavailable`、`logs_unavailable`、`invalid_instance`、`server_unavailable`、`startup_cancelled`、`daemon_failed`、`shutdown_failed`，以及下方被提升的业务错误码）；也包含 `worker-terminal` 失败、内部诊断入口常规失败及 macOS 上的 `--check-pidfd`。 |
| `4` | 锁冲突：`privatefs.ErrLocked`（`native()` 路径输出 `reason="locked"`，覆盖 `lifecycle.lock` 与会话目录 `lock`；`--hold-lock` 静默返回 `4`）以及 `--check-sqlite` 的 `localstore.ErrLocked`（静默返回 `4`）。 |
| `5` | 内部诊断专属码：`--check-sqlite` 检测到库损坏（`localstore.ErrDamaged`）；Linux `--signal-managed` 参数/进程身份/命令行哈希校验或发信号失败；macOS 上 `--signal-managed` 固定返回 `5`。 |
| `6` | 仅 `connie status` 且返回 `state == "stopped"` 时（`daemon status` 与 `doctor` 不返回 `6`）。 |

当 `native()` 捕获到 `*daemon.HTTPError`（Server HTTP）或 `*control.ResponseError`（Daemon Unix Socket）时，若错误体 `code` 属于以下 9 项白名单，CLI 会将失败 `reason` 从 `"unavailable"` 提升为该业务码（退出码仍为 `3`）：

- `unauthorized`、`not_ready`、`invalid_request`、`invalid_binding`、`conflict`、`request_conflict`、`expired`、`not_found`、`claim_outcome_unknown`。

未列入上述白名单的错误码（例如 Daemon `intervene` 返回的 `not_intervenable`、Server 返回的 `capability_unavailable` / `task_cancel_pending`）在 CLI 侧统一收敛为 `reason="unavailable"`、退出码 `3`。

### 环境变量

下表仅列出 CLI 代码实际读取的环境变量：

| 变量名 | 读取位置与作用 |
| --- | --- |
| `CONNIE_HOME` | 本机主目录。`native()` 经 `lifecycle.Home()` 读取：未设置或为空串时回退 `~/.connie` 并做 `filepath.Abs`。`connie logs` 单独通过 `os.LookupEnv("CONNIE_HOME")` 读取：未设置时回退 `~/.connie`，**显式设为空串时直接报 `home_unavailable`（退出码 `3`）**，不经过 `lifecycle.Home()`（之后由 `lifecycle.ReadLogs` 内部执行 `filepath.Abs`）。 |
| `CONNIE_SERVER` | 覆盖协作命令的目标 Server origin；未设置时从 `$CONNIE_HOME/run/instance.json` 推导 `http://127.0.0.1:<port>`。 |
| `CONNIE_USER_TOKEN`、`CONNIE_WORKER_TOKEN`、`CONNIE_ROUTER_TOKEN` | 按命令角色拼接 `CONNIE_<ROLE>_TOKEN` 读取显式角色 Bearer 凭据。 |
| `CONNIE_SESSION_ID` | 本地会话路径（`localSession`）的默认 `session_id`（优先级低于 `--session`）；对 `worker` 角色非强制本地命令，在未设置 `CONNIE_WORKER_TOKEN` 时也作为触发 `localSession` 的条件之一。 |
| `CONNIE_SESSION` | 直连 HTTP 路径的 JSON 角色上下文，最大 `64 KiB`（超长或非法 JSON 返回 `invalid_options`），可包含字段：`space_id`、`worker_id`、`task_id`、`session_id`、`scope`（`dispatch` 必填）、`evidence`、`seq`、`artifact_ids`（直连 `report` 使用）。若传 `--session` 且与 `session_id` 不等（含未设置 `CONNIE_SESSION`），拒绝执行。 |
| `CONNIE_SPACE_ID` | 直连 HTTP 路径的 `space_id` 回退（优先级：`--space` > `CONNIE_SESSION.space_id` > `CONNIE_SPACE_ID`）。 |
| `CONNIE_TASK_ID` | 直连 HTTP 路径的 `task_id` 回退（优先级：`--task` > `CONNIE_SESSION.task_id` > `CONNIE_TASK_ID`）。 |
| `CONNIE_WORKER_ID` | 直连 HTTP 路径 `detach` 的 `worker_id` 回退（优先级：`CONNIE_SESSION.worker_id` > `CONNIE_WORKER_ID`）。 |

**受管子进程与宿主运行环境（非日常 CLI 用户开关）**：

- `CONNIE_MANAGED_INSTANCE`、`CONNIE_MANAGED_LOG`、`CONNIE_HOST_MODE`：由 `lifecycle.Instance.start` 在拉起受管 `connie server` 时注入，分别用于启用受管门禁与 HMAC 校验、受管日志轮转文件及 `/workbench/host.json` 宿主模式响应（详见 [server.md](server.md#启动参数与受管门禁)）。
- `CONNIE_CODEX_BIN`：由 `lifecycle.Instance.start` 按白名单透传给受管 Daemon 并在 `host.New` 中读取，用于指定真实模式下的 Codex 可执行文件（默认 `codex`，详见 [daemon.md](daemon.md#codex-宿主运行时与-json-rpc-适配)）。受管拉起时仅透传 `PATH`、`HOME`、`LANG`、`LC_ALL`、`LC_CTYPE`、`TERM`、`CONNIE_CODEX_BIN`、`DISPLAY`、`WAYLAND_DISPLAY`、`XDG_RUNTIME_DIR`、`DBUS_SESSION_BUS_ADDRESS`、`TMUX`。

## 角色分流、脱敏与制品安全拦截

### 四类调用路由规则

1. **受管生命周期与诊断路径（`lifecycle`）**：`up`、`daemon start`、`stop`、`daemon stop`、`status`、`daemon status`、`doctor`、`logs`、`skill install` 均不走 `collaboration()`；启停门禁、进程身份核验、SQLite 检查与日志白名单实现详见 [daemon.md](daemon.md#受管生命周期安装与诊断)。其中 `status` / `daemon status` / `doctor` 在传入 `--worker` 时直接以 `config/identity.json` 的 `identity.User` 经 Unix Socket 调用 `worker_status` 或 `intervene`。
2. **本地会话路径（`localSession`，`session.go`）**：
   - **进入条件**：`attach`、`collab start`、`inbox`、`claim` **强制**进入本路径；其余 `worker` 角色命令（`detach`、`context`、`ask-router`、`report`、`artifact add`）当未设置 `CONNIE_WORKER_TOKEN` 且提供了 `--session` 或 `CONNIE_SESSION_ID` 时，同样进入本路径。
   - **前置条件与锁**：要求本机 `run/instance.json` 存在存活配置的 `daemon` 条目且解析出的 `origin` 等于 `instance.Origin()`（否则报错）。操作全程持有 `$CONNIE_HOME/sessions/<daemon_id>/<session_id>/lock` 互斥锁，读写同目录 `binding.json`（字段见 [storage.md](storage.md#本机私有文件与磁盘制品实体)）。
   - **`controlled` 模式**：全部经 Unix Socket 调 Daemon（`start_controlled`、`attach`、`controlled_context`、`controlled_question`、`detach_controlled`），使用 `identity.User` 鉴权；在受控绑定上调用 `inbox`、`claim`、`report`、`artifact add` 会直接被本地拒绝（需原生宿主证据）。
   - **`cooperative` 模式**：
     - `attach` / `collab start` 先写 `pending_attach` 到 `binding.json`，再经 IPC 调 `attach_cooperative` / `start_cooperative` 登记本地密钥摘要（Daemon 桥接细节见 [daemon.md](daemon.md#已有会话自主协作链路)）。
     - `claim` 先将 `pending_claim` 与 `claim_request` 落盘，再经 IPC 调 `claim_cooperative`。失败按三态处置：首次建连失败（`control.DialError`）、服务端/Daemon 明确未发出（`claim_outcome="not_sent"` 且非待决重试或状态 `404`）、或明确业务拒绝（`claim_outcome="rejected"`）时清空 `pending_claim`；其余未决错误（如 `claim_outcome_unknown` 或非结构化拒绝）**保留** `pending_claim` 与原 `claim_request`，阻止认领其他任务或 `detach`，要求对同一任务幂等重放。
     - `inbox`、`context`、`ask-router`、`detach`、`report`、`artifact add` 不落盘 Bearer 凭据，每次先经 IPC 向 Daemon 申请 `member_credential`（任务相关命令 `report` / `artifact add` 申请 `task_credential`），再通过 `daemon.HTTP` 直连 Server `/v1/collab/*`；若 Server 返回 `401` 或携带 `X-Connie-Credential-Stale: true` 的 `403`，自动以 `refresh=true` 重签一次凭据并重试请求。
     - `report` 在发送前将含序号的请求体持久化到 `pending_report`，收到 `last_seq >= seq` 后才清空并推进本地 `seq`（`result` 同时清空 `task_id`/`claim_id`，若状态为 `detaching` 则推进至 `detached`）。
3. **用户角色路径（`role="user"`，`collaboration.go`）**：
   - 除 `login` 外，优先读取 `$CONNIE_HOME/user.json`：若文件存在且当前解析出的 `origin` 非空并与 `saved.Server` 不一致，拒绝执行；否则直接使用 `saved.Server` 与 `saved.Token`（覆盖 `CONNIE_USER_TOKEN`）。
   - 若仍无 token（无 `user.json` 或执行 `login` 且未设 `CONNIE_USER_TOKEN`），且目标 `origin` 等于本机受管 `instance.Origin()`，先调 `instance.VerifyServer` 做 HMAC 验身，再回退读取 `config/identity.json` 的 `identity.User`。
   - 例外：`session open` 虽按 `user` 角色解析 origin 与 token，但要求本地受管 Daemon 存在且 `origin == instance.Origin()`，实际经 Unix Socket 调用 `{"op":"open_session"}`，不请求 `/v1/collab/*`。
   - `login` 校验 `GET /v1/collab/approvals` 通过后将 `{server, token}` 原子写入 `$CONNIE_HOME/user.json`（`0600`）。
4. **角色直连 HTTP 路径（`router` 全部命令与显式携带 `CONNIE_WORKER_TOKEN` 的非强制本地 `worker` 命令）**：
   - 要求 `origin` 与对应 `CONNIE_<ROLE>_TOKEN` 均非空，通过无代理、无压缩、15 秒超时且禁用重定向的 `daemon.HTTP` 直连 `/v1/collab/*`。
   - 所有 `POST` 请求自动填充 `request_id`（优先 `--request-id`，否则 `host.ID()`）；本地 `localSession` 路径则按命令各自生成或持久化确定性 `request_id`（如 `inbox --ack` 为 `inbox:<id>`、`detach` 为 `<attach_request>:detach`）。

### CLI 侧输出脱敏（`scrub`）

所有经 `collabRequest`（`collaboration.go`）发出的 Server HTTP JSON 响应均限制单响应 `<= 4 MiB`、使用 `UseNumber()` 保留整型精度，并在返回给 `emitNative` 前执行递归脱敏 `scrub(out, token)`：

- 递归删除对象中键名为 `token`、`approval_ticket`、`attach_proof`、`lease` 的字段。
- 将任意字符串值中出现的当前请求 `token` 原文及匹配 `(?i)Bearer [A-Za-z0-9._~+/=-]+` 的文本替换为 `[redacted]`。
- 该脱敏覆盖全部直连 HTTP 角色命令以及 `cooperative` 模式中 CLI 直连 Server 的命令；经 Unix Socket `control.Call` 返回的载荷由 Daemon 侧控制，不经过 `scrub()`。

### 制品上传与敏感路径拦截（`artifact add`）

`server/internal/cli/artifact.go` 在读取和上传本地文件前执行严格文件类型与路径安全检查：

1. **普通文件与大小门禁**：先以 `os.Lstat` 确认目标为普通文件且大小 `<= 32 MiB`；随后以 `unix.Open(..., O_RDONLY|O_NONBLOCK|O_NOFOLLOW|O_CLOEXEC)` 打开，并用 `fstat` + `os.SameFile` 二次校验未在检查与打开之间被替换且读取字节不超过 `32 MiB`。
2. **敏感文件与目录拦截（`checkArtifactPath`）**：
   - 通过 `os.SameFile` 阻断已知私有文件及其任意硬链接别名：`$CONNIE_HOME` 下的 `user.json`、`daemon.json`、`config/identity.json`、`config/server.json`、`run/instance.json`、`router-home/auth.json`、`worker-home/auth.json`、`router-home/config.toml`、`worker-home/config.toml`、`daemon-token`、`run/daemon-token`、`runtime/daemon-token`，用户目录下的 `~/.codex/auth.json`，以及枚举 `$CONNIE_HOME/sessions/*/binding.json` 与 `$CONNIE_HOME/sessions/*/*/binding.json`（兼容旧扁平布局）。
   - 对输入绝对路径及其 `EvalSymlinks` 真实路径、以及 `$CONNIE_HOME` 与其真实路径逐对判定归属：落入 `config/`、`sessions/`、`router-home/`、`worker-home/` 任意深度的文件一律拒绝；落入 `run/`、`runtime/`（任意深度）或 `$CONNIE_HOME` 首级路径段（含直接子文件及其子树）中，若路径段（忽略大小写）为 `auth`、`auth.json`、`credential`、`credentials`、`credential.json`、`credentials.json`、`daemon-token`、`daemon-token.json`、`connection.json`、`daemon.json`、`user.json` 一律拒绝。位于 `$CONNIE_HOME/data/workspace/` 下的正常业务文件允许发布。
3. **两步上传协议**：计算全文 SHA-256 十六进制串同时作为 `artifact_id` 与 `hash`，先 `POST /v1/collab/spaces/{space}/tasks/{task}/artifacts` 登记元数据（`type="application/octet-stream"`），再 `PUT .../artifacts/{artifact_id}` 上传原始字节（响应上限 `64 KiB`），成功返回 `{"state": "published", "artifact_id": "<sha256>"}`。自主会话模式下两步均经 `task_credential` 并在认证失效时自动续签重试一次。

## 当前保留的 CLI 子命令清单

以下按源码分组列出当前实现的全部命令、参数与调用边界（所有经 `options()` 的命令均可额外传入通用布尔开关 `--json`）。

### 元命令与进程入口

| 命令 | 关键标志与位置参数 | 用途及与 Server/Daemon 关系 |
| --- | --- | --- |
| `help` / `--help` / `-h`（及空参、仅 `--json`） | 无 | 向 stdout 打印命令摘要帮助文本并退出 `0`。 |
| `version` | `[--json]` | 打印内嵌构建版本号（默认 `dev`）；不访问 Server/Daemon。 |
| `server` / `server run` | Go `flag`：必需 `--listen`、`--db`、`--artifacts`、`--config`；可选 `--managed-generation`；支持 `-h`/`--help` | 直接进入 `app.Run` 启动协调服务端进程。当 `CONNIE_MANAGED_INSTANCE` 非空时进入受管 stdin 单字节门禁（与 `--managed-generation` 均须为 64 位小写十六进制）。服务端内部装配与门禁见 [server.md](server.md#启动参数与受管门禁)。 |
| `daemon` / `daemon run` | `[--mock]` `[--managed]` `[--server <origin>]` `[--socket <path>]` `[--generation <id>]` `[--router-backend app-server\|exec]` | 进入 `daemon.Run` 运行协作守护进程（无二级词 `connie daemon` 默认等效 `daemon run`）。`--router-backend` 默认 `app-server`；`--socket` 默认 `$CONNIE_HOME/run/control.sock` 且父目录必须精确为 `$CONNIE_HOME/run`；未传 `--server` 时从 `run/instance.json` 读取 origin；`--managed` 阻塞读取 stdin 单字节 `0x01` 并强制 `--server` 为 `http://127.0.0.1:<port>` 回环地址；进程统一设 `umask(0077)`，结构化日志写 `$CONNIE_HOME/logs/daemon.log` 且正常退出不输出 stdout JSON。守护进程主循环见 [daemon.md](daemon.md#daemon-主循环扫描对账恢复工作处理与出站队列)。 |

### 受管生命周期、诊断与技能命令

| 命令 | 关键标志与位置参数 | 用途及与 Server/Daemon 关系 |
| --- | --- | --- |
| `up` | `[--port 1..65535]` `[--mock]` `[--router-backend app-server\|exec]` `[--foreground]` `[--force-skill]` `[--no-skill-sync]` `[--no-open]` | 调 `lifecycle.Instance.Up` 持 `run/lifecycle.lock` 初始化目录/身份并按门禁协议拉起或复用受管 Server 与 Daemon，成功后输出 `Instance.Status`。默认端口 `8787`、宿主模式 `real`、后端 `app-server`。互斥：`--mock` 与 `--router-backend`；`--force-skill` 与 `--no-skill-sync`。除非 `--no-skill-sync`，会调用 `InstallSkill`。`--foreground` 就绪后阻塞至终止信号，再调 `StopStarted` 仅停本次新拉起的组件代次。`--no-open` 为无效果兼容开关（见下文）。启停门禁表见 [daemon.md](daemon.md#实例启停与门禁协议connie-up--connie-stop)。 |
| `daemon start` | 与 `up` 共用全部标志与互斥约束 | 等效 `up` 但设置 `DaemonOnly=true`：仅拉起或复用受管 Daemon，要求受管 Server 已通过 HMAC 健康校验，不自动启动 Server。 |
| `stop` | `[--component server\|daemon\|all]` | 调 `lifecycle.Instance.Stop`（省略 `--component` 等效 `all`）先经 Unix Socket `shutdown` 停 Daemon（兼容无清单时的 `run/control.sock`），再经 HMAC `POST /_connie/shutdown` 停 Server，输出 `state="stopped"`。 |
| `daemon stop` | 接受 `[--component ...]` 但强制覆盖为 `daemon` | 仅停止 Daemon，不影响 Server。 |
| `status` | `[--watch]` `[--worker <id>]` `[--intervene]` | 无 `--worker` 时调 `Instance.Status` 汇总 Server `/healthz` HMAC 与 Daemon IPC `status`（`stopped` 时退出码 `6`）；带 `--worker` 时经 Unix Socket 调 `worker_status` 或 `intervene`（`--intervene` 必须配合 `--worker` 且不能与 `--watch` 共用，当前主路径不可介入，见下文）。`--watch` 每秒刷新。 |
| `daemon status` | 与 `status` 共用标志 | 无 `--worker` 时仅调 `Instance.DaemonStatus`（Daemon Unix Socket `status`），不探测 Server，且不返回退出码 `6`。带 `--worker` 行为同 `status`。 |
| `doctor` | 与 `status` 共用标志 | 先调 `Instance.Doctor` 校验 `$CONNIE_HOME` 与 `data/` 目录权限、对已存在的 `server.db`/`daemon.db` 做只读 `quick_check(1)` 并探测临时库写入（`ProbeWrite`）。若 `instance.json` 无受管端口则直接返回 `state="ready"`；否则继续按 `status` 逻辑读取运行态（支持 `--watch`/`--worker`），不返回退出码 `6`。 |
| `logs` | Go `flag`：`[--component all\|server\|daemon]` `[--tail 0..100000]` `[--follow]` `[--json]` | 不经过 `native()`，直接调 `lifecycle.ReadLogs` 读取 `$CONNIE_HOME/logs/{server,daemon}.log[.1]` 并应用字段白名单（默认 `--component all`、`--tail 100`）；不连接 Server/Daemon。 |
| `skill install` | `[--force]` | 调 `lifecycle.InstallSkill` 将内置 `skills/collab/SKILL.md` 写入 `$CONNIE_HOME/skills/collab/SKILL.md`（若已被用户修改且未传 `--force` 则拒绝覆盖）。**注意**：当前 Go 实现**仅**写入 `$CONNIE_HOME/skills/collab/SKILL.md`，**不会**同步到 `~/.codex/skills/connie-collab`。 |

### 用户角色命令

非 `login` 命令在 `$CONNIE_HOME/user.json` 存在时优先采用其中保存的 `server` 与 `token`（否则读取 `CONNIE_USER_TOKEN`）；仍无 token 且指向本机受管实例时，经 Server HMAC 验身后回退 `config/identity.json` 的 `identity.User`：

| 命令 | 关键标志与位置参数 | 用途及与 Server/Daemon 关系 |
| --- | --- | --- |
| `login` | 无 | 调 `GET /v1/collab/approvals` 校验 `origin` 与用户 Token 有效后，写入 `$CONNIE_HOME/user.json`（`0600`），返回 `state="authenticated"`。 |
| `session open` | `--cwd <abs_path>` `--tool codex` | 要求本机受管 Daemon 存在且 `origin == instance.Origin()`；经 Unix Socket 发 `{"op":"open_session","cwd":...,"tool":"codex"}` 由 Daemon 在后台无窗拉起受控会话（不请求 `/v1/collab/*`）。 |
| `approvals list` | 无 | 直连 Server `GET /v1/collab/approvals` 列出待审批受控 Worker 派生请求（结果经 `scrub` 脱敏）。 |
| `approvals approve` | `--binding-hash <64hex>` `[--request-id <id>]` + 1 位置参数 `<approval_id>` | 直连 Server `POST /v1/collab/approvals/{id}` 提交 `decision="approve"` 与 `binding_hash`。 |
| `approvals reject` | `--binding-hash <64hex>` `[--request-id <id>]` + 1 位置参数 `<approval_id>` | 直连 Server `POST /v1/collab/approvals/{id}` 提交 `decision="reject"` 与 `binding_hash`。 |

### Worker 与本地会话协作命令

本组命令（`role="worker"`）存在**本地会话路径（`localSession`）**与**显式 `CONNIE_WORKER_TOKEN` 直连 HTTP 路径**两条实现通道：

| 命令 | 关键标志与位置参数 | 路由与行为边界 |
| --- | --- | --- |
| `collab start` | `[--goal <text>]` `[--session <id>]` `[--request-id <id>]` `[--mode controlled\|cooperative]` `[--cwd <abs>]` `[--name <display>]` | **强制走本地会话**（两种模式均由 Daemon 要求非空 `--goal`）。`controlled` 要求显式提供已有受控会话 `--session`（或 `CONNIE_SESSION_ID`，匹配 `^[a-zA-Z0-9_-]{1,100}$`）并调 IPC `start_controlled`（返回 `state="wake_accepted"`，默认 `request_id` 为 `<session>:create`，`--cwd`/`--name` 不生效）；`cooperative`（默认）未传 `--session` 时自动生成 `cs_<32hex>`（显式传入须匹配 `^cs_[A-Za-z0-9_-]{1,80}$`），`--cwd` 默认当前目录、`--name` 默认 `session`，先落盘 `pending_attach` 再调 IPC `start_cooperative`。 |
| `attach` | `[--space <id>]` `[--mode controlled\|cooperative]` `[--session <id>]` `[--name <display>]` `[--cwd <abs>]` `[--request-id <id>]` | **强制走本地会话**（两种模式均由 Daemon 要求非空 `--space`）。`controlled` 要求显式提供已有受控会话 `--session`（或 `CONNIE_SESSION_ID`）并调 IPC `attach`（默认 `request_id` 为 `<session>:attach:<space>`，`--cwd`/`--name` 不生效）；`cooperative`（默认）未传 `--session` 自动生成 `cs_<32hex>`，先落盘 `pending_attach` 再调 IPC `attach_cooperative`（已挂载且参数一致时直接返回绑定视图）。 |
| `inbox` | `[--session <id>]` `[--ack <item_id>]` `[--after <cursor>=0]` | **强制走本地会话**（仅 `cooperative` 允许；`controlled` 拒绝）。通过 IPC 取 `member_credential` 后直连 Server：带 `--ack` 调 `POST .../workers/{worker}/inbox/{id}/ack`（`request_id="inbox:<id>"`，同时传 `--after` 时优先执行 `--ack`），否则调 `GET .../workers/{worker}/inbox?after=<after>`。 |
| `claim` | `[--session <id>]` `[--request-id <id>]` + 1 位置参数 `<task_id>` | **强制走本地会话**（仅 `cooperative` 且 `state=="attached"`、当前无已认领任务时允许）。先落盘 `pending_claim` 与 `claim_request`，再经 IPC 调 `claim_cooperative`；按 `not_sent` / `rejected` / `unknown` 三态决定清空或保留 `pending_claim`（详见上文与 [daemon.md](daemon.md#已有会话自主协作链路)）。 |
| `detach` | `[--session <id>]` | **本地 `controlled`**：IPC `detach_controlled`（`request_id=<attach_req>:detach`）并更新 `binding.json`。<br>**本地 `cooperative`**：有 `pending_claim` 时拒绝；已 `detached` 直接返回视图；否则凭 `member_credential` 调 `POST .../workers/{worker}/detach` 并落盘 `detached`/`detaching`。<br>**HTTP 直连**（设 `CONNIE_WORKER_TOKEN`）：取 `CONNIE_SESSION.worker_id` 或 `CONNIE_WORKER_ID` 调 `POST .../workers/{worker}/detach`。 |
| `context` | `[--session <id>]` `[--watch]` | 支持 `native()` 层 `--watch` 每秒刷新。**本地 `controlled`**：IPC `controlled_context`；**本地 `cooperative`**：凭 `member_credential` 调 `GET /v1/collab/spaces/{space}`；**HTTP 直连**：直接 `GET /v1/collab/spaces/{space}`。 |
| `ask-router` | `[--session <id>]` + 1 位置参数 `<question>` | **本地 `controlled`**：IPC `controlled_question`；**本地 `cooperative`**：凭 `member_credential` 调 `POST .../spaces/{space}/questions`；**HTTP 直连**：直接 `POST .../spaces/{space}/questions`。均使用 `host.ID()` 作为 `request_id`。 |
| `report` | `[--session <id>]` `[--task <id>]` `[--seq <n>]` `[--summary <text>]` `[--evidence <json>]` `[--request-id <id>]` `[--state <s\|f\|c>]` `[--outcome <s\|f\|c>]` + 1 位置参数 `progress\|blocked\|result` | **两条路径行为不同**：<br>1. **本地 `cooperative`（`session.go`）**：仅允许已认领匹配任务；**禁止传入 `--evidence`**；非 `result` 禁止 `--state`/`--outcome`；`result` 时 `outcome`/`state`（优先级 `--outcome` > `--state` > 默认 `succeeded`）仅允许 `succeeded\|failed\|cancelled` 并自动附带 `self_report` 证据（`work_finished=true`）；`--seq` 若指定须等于 `binding.seq + 1`；先写 `pending_report` 落盘再凭 `task_credential` 调 `POST .../tasks/{task}/reports`。<br>2. **本地 `controlled`**：直接拒绝。<br>3. **HTTP 直连（`collaboration.go`）**：需 `seq >= 1`（`--seq` 或 `CONNIE_SESSION.seq`）；接受合法 JSON 的 `--evidence`（或 `CONNIE_SESSION.evidence`）与 `CONNIE_SESSION.artifact_ids`；**解析但忽略 `--state`/`--outcome`**。 |
| `artifact add` | `[--session <id>]` `[--request-id <id>]` + 1 位置参数 `<file_path>` | **本地 `controlled`**：直接拒绝。<br>**本地 `cooperative`**：要求已认领任务，凭 `task_credential` 执行安全路径拦截与两步 `POST`+`PUT` 上传。<br>**HTTP 直连**：要求从 `CONNIE_SESSION.task_id` 或 `CONNIE_TASK_ID` 解析出 `task`，以 `CONNIE_WORKER_TOKEN` 执行相同安全拦截与两步上传。 |

### Router 角色命令

本组命令（`role="router"`）均走直连 Server HTTP（`/v1/collab/*`），需配置目标 `origin`、`CONNIE_ROUTER_TOKEN` 及 `space`（`--space`、`CONNIE_SESSION.space_id` 或 `CONNIE_SPACE_ID`）：

| 命令 | 关键标志与位置参数 | 用途及目标 Server 路由 |
| --- | --- | --- |
| `space view` | `[--space <id>]` | `GET /v1/collab/spaces/{space}` 查看空间详情。 |
| `workers list` | `[--space <id>]` | `GET /v1/collab/spaces/{space}/workers` 查看空间成员与能力。 |
| `collab log` | `[--space <id>]` | `GET /v1/collab/spaces/{space}/log` 读取空间协作日志（**已实现，顶层帮助文本未展开**）。 |
| `artifacts list` | `[--space <id>]` | `GET /v1/collab/spaces/{space}/artifacts` 列出空间制品清单。 |
| `dispatch` | `[--space <id>]` `--worker <id>` `--instruction <text>` `[--request-id <id>]` | `POST /v1/collab/spaces/{space}/tasks` 派发任务；**强制要求 `CONNIE_SESSION` 中提供非空 `scope`**，否则报 `invalid_options`。 |
| `steer` | `[--space <id>]` `[--task <id>]` `--instruction <text>` `[--request-id <id>]` | `POST /v1/collab/spaces/{space}/tasks/{task}/steer` 引导在途受控任务（`task` 可回退 `CONNIE_SESSION.task_id` / `CONNIE_TASK_ID`）。 |
| `cancel` | `[--space <id>]` `[--task <id>]` `--reason <text>` `[--request-id <id>]` | `POST /v1/collab/spaces/{space}/tasks/{task}/cancel` 取消任务。 |
| `decision request` | `[--space <id>]` `--question <text>` `[--request-id <id>]` | `POST /v1/collab/spaces/{space}/decisions` 向用户发起决策请求。 |
| `reply` | `[--space <id>]` `--message <id>` `--text <text>` `[--request-id <id>]` | `POST /v1/collab/spaces/{space}/messages/{message}/replies` 回复用户消息或自主提问（当前实现仍保留）。 |
| `collab finish` | `[--space <id>]` `--summary <text>` `[--request-id <id>]` | `POST /v1/collab/spaces/{space}/finish` 提交结案摘要并结束空间（`--summary` 必填；**已实现，顶层帮助文本未展开**）。 |
| `worker spawn` | `[--space <id>]` `--role <role>` `--cwd <abs_path>` `--tool codex` `--reason <text>` `[--request-id <id>]` | `POST /v1/collab/spaces/{space}/spawns` 发起受控 Worker 派生审批申请（`--tool` 仅允许 `codex`，`--cwd` 须为绝对路径）。 |

## 隐藏、内部诊断、仅测试覆盖与兼容入口

以下入口或标志虽存在于当前二进制代码中，但**不属于**普通用户现行功能，使用时须按代码边界区分：

1. **六个隐藏内部诊断辅助入口（`cli.go` -> `app.Run` -> `app/managed.go:managementUtility`）**：
   - 均未出现在帮助文本中，且 `managementUtility` 严格要求 `len(args) == 2`（若传入非 2 个参数，包括前置 `--json` 导致变为 3 个参数，会穿透到 `app.run` 并以 `connie server` 参数错误退出 `1`；同样 `connie server <flag> <arg>` 若恰好 2 个参数也会命中此分支）：
     - `--check-pidfd <arg>`：`<arg>` 仅作 2 参数占位；Linux 探测 `pidfd_open`/`pidfd_send_signal` 可用性返回 `0`/`3`；macOS 固定返回 `3`。
     - `--signal-managed <pid,boot_id:start_time,cmdline_sha256,SIGTERM|SIGKILL[,expected_arg]>`：Linux 通过 `pidfd` 核验进程启动标识、`/proc/<pid>/cmdline` SHA-256 及可选参数后发信号，进程已退出或发送成功返回 `0`，校验/发送失败返回 `5`；macOS 固定返回 `5`。
     - `--check-sqlite <path>`：调用 `localstore.Check` 校验数据库及 `-wal`/`-shm`/`-journal` 私有权限并执行只读 `PRAGMA quick_check(1)`；返回 `0`（正常）、`4`（`ErrLocked`）、`5`（`ErrDamaged`）、`3`（其他错误）。
     - `--probe-sqlite-write <dir>`：调用 `localstore.ProbeWrite` 在目录内建临时库写表并复查；返回 `0` 或 `3`。
     - `--check-config <path>`：读取并调用 `server.ParseConfig` 校验服务端配置 JSON；返回 `0` 或 `3`。
     - `--hold-lock <path>`：以 `privatefs.Lock(path, true)` 持锁，成功后向 stdout 打印 `locked` 并阻塞读 stdin 至 EOF；返回 `0`、`4`（锁冲突）或 `3`。
2. **隐藏且主路径未接入入口：`worker-terminal <socket_path>`（`cli.go` -> `host.RunTerminal`）**：
   - 未出现在帮助文本中，要求传入恰好 1 个 Unix Socket 路径，校验 stdin/stdout 均为 TTY（`TIOCGWINSZ`）且 socket 权限 `0600` 后发送握手字节 `0x01` 并双向透传标准输入输出（失败无文本提示，直接返回退出码 `3`）。
   - 主路径 `host.Runtime.Launch` 固定以空终端启动器拉起后台无窗受控 Worker（`visible=false`、`intervenable=false`），唯一构造 `worker-terminal` 参数的 `terminalLauncher.launch`（`server/internal/host/terminal.go:117`）在主路径不可达；`host/terminal.go` 中的终端发现、`terminalLauncher.launch` 缺失目录错误分支、`launchWorker` 注入终端分支与 `Takeover` 仅在单元测试（`server/internal/host/host_test.go`）中覆盖，`worker-terminal` 子命令及 `host.RunTerminal` 本身在仓库内无生产调用方，也无直接单测覆盖（详见 [daemon.md](daemon.md#codex-宿主运行时与-json-rpc-适配)）。
3. **现行不可用的介入开关：`status --worker <id> --intervene`**（`daemon status` / `doctor` 共用解析）：
   - 会向 Daemon 发送 `{"op":"intervene","worker_id":"<id>"}`，但因主路径受控 Worker 均不可见且不可介入，Daemon 固定返回 `409 not_intervenable`；CLI 侧未提升 `not_intervenable`，对外表现为 `unavailable`、退出码 `3`。
4. **兼容保留的无效果开关与静默覆盖参数**：
   - `up --no-open` / `daemon start --no-open`：`options()` 解析该布尔开关但从未写入 `lifecycle.UpOptions`，当前实现无自动打开浏览器行为，该开关无任何效果。
   - `daemon stop --component <any>`：与 `stop` 共用选项表，但在合法性校验前被无条件覆盖为 `component="daemon"`，传入值实际不生效。
   - 直连 HTTP 路径的 `report --state` / `--outcome`：被解析但未写入请求体。
   - `controlled` 模式的 `attach` / `collab start` 传入 `--cwd` / `--name`：被解析但未发送到 Daemon。

## 未决事项

以下边界在当前源码中无注释或显式配置说明，仅记录现状与源码位置：

1. **技能模板文档与 Go CLI 实现存在两处漂移**：`skills/collab/SKILL.md` 提及环境变量 `CONNIE_COLLAB_SESSION` 与 `connie up` 同步到 `~/.codex/skills/connie-collab`，而当前 Go 实现实际读取 `CONNIE_SESSION_ID`/`CONNIE_SESSION`（`server/internal/cli/collaboration.go:78`、`session.go:49`），且 `lifecycle.InstallSkill` 仅写入 `$CONNIE_HOME/skills/collab/SKILL.md`（`server/internal/lifecycle/instance.go:166-193`）。后续以哪一侧对齐未决。
2. **Daemon 控制通道 `op="approvals"` 未被 CLI 调用**：`server/internal/daemon/run.go:105-110` 实现了 `approvals` IPC 操作，但当前 `connie approvals list` 始终直连 Server HTTP（`server/internal/cli/collaboration.go:147-148`），该 IPC 操作是否保留或复用未决。
3. **六个隐藏内部诊断入口的现行调用方**：`server/internal/cli/cli.go:52-53` 与 `server/internal/app/managed.go:65-115` 保留了 `--check-pidfd` 等六个命令行入口，但仓库内 `lifecycle`、`scripts/` 与 `tests/` 均未以子进程方式调用它们（进程内直接调 `localstore`/`process`），是否继续作为独立子命令维护未决。
4. **`connie logs` 与 `lifecycle.Home()` 对空串 `CONNIE_HOME=""` 处理不一致**：`server/internal/cli/logs.go:42-52` 对显式空串返回 `home_unavailable`，而 `server/internal/lifecycle/instance.go:56-66` 回退 `~/.connie`，是否统一未决。
5. **业务错误码提升白名单范围**：`server/internal/cli/native.go:288-291` 仅提升 9 个错误码，未包含 `not_intervenable`、`capability_unavailable`、`task_cancel_pending` 等，是否扩展白名单未决。
6. **兼容保留与主路径未接入入口的去留**：`--no-open`（`server/internal/cli/native.go:93`，集成测试 `tests/integration/lifecycle_test.go:66,70,86` 仍传入）、`worker-terminal`（`server/internal/cli/cli.go:42-46`、`server/internal/host/terminal.go:117,179`）与 `--intervene`（`server/internal/daemon/worker.go:381-392`）后续是重新接通还是清理未决。
