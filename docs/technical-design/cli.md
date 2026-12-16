# Connie 命令行

Connie 提供一个无需 CGO 的 Go 可执行文件 `connie`。同一个文件既能执行日常命令，也能启动本机守护进程（Daemon）和协调服务端（Server）。Daemon 管理本机 Agent 会话，Server 维护空间、审批和任务等协作状态。

跨组件流程见[系统架构](architecture.md)。组件内部细节见[本机守护进程](daemon.md)、[协调服务端](server.md)和[存储设计](storage.md)。

## 一条命令怎么走

先看命令要操作什么。查版本、读日志可以在本机直接完成。启停和健康检查交给本机实例管理。打开本机会话由 Daemon 处理，审批和 Router 的操作则发往 Server。有些自主会话命令会先向 Daemon 取凭据，再用它向 Server 发请求。

```mermaid
flowchart TB
  CLI["你在终端输入 connie 命令"]
  CLI -->|帮助、版本、日志| LOCAL["直接显示信息或读取本机文件"]
  CLI -->|启停、状态、诊断| LIFE["管理本机实例"]
  CLI -->|打开本机会话、处理会话绑定或认领| DAEMON["通过本机套接字联系 Daemon"]
  CLI -->|登录、审批、Router 操作| SERVER["通过 HTTP 联系协调 Server"]
  CLI -->|直接运行 server 或 daemon| RUN["当前进程作为 Server 或 Daemon 运行"]
  LIFE -->|查询或停止守护进程| DAEMON
  LIFE -->|检查或停止本机服务端| SERVER
  DAEMON -->|自主会话取到凭据后由 CLI 发请求| SERVER
```

Server 在启动时读取私有 IM 渠道配置，并启动项目设置启用的接入。独立 Server 使用 `--im-config-dir PATH` 指定私有配置目录。使用 `connie logs --component server --follow` 查看受管实例的 IM 日志。 [IM 流程](architecture.md#im-流程)

## 在终端怎么传参数、读结果

- 直接运行 `connie`，或传 `help`、`--help`、`-h`，会在标准输出显示命令摘要并以 `0` 退出。只传 `--json` 也会显示摘要。摘要省略了部分二级命令和内部入口。子命令中只有 `server [run]` 提供独立帮助，其他命令一般会把 `--help` 当作非法参数。需要一个位置参数的命令会把单横线参数当成位置参数。
- 对支持 `--json` 的命令，可以写成 `connie --json status` 或 `connie status --json`。像 `daemon status` 这样的两词命令也允许把 `--json` 放在两个词之间，其他选项应放在完整命令名之后。省略 `daemon` 的第二个词时默认执行 `daemon run`。未知的顶层命令返回 `unknown_command`，缺少或写错第二个词通常返回 `invalid_options`。
- 多数命令使用长选项。开关直接写 `--watch` 这类名字，带值的选项可以写 `--session ID` 或 `--session=ID`。开关不能写成 `--watch=true`，值不能为空，分开写的值不能以 `--` 开头。命令会拒绝未知或重复的选项，并检查位置参数的个数。用 `--` 可以结束选项读取。`context --watch` 只识别单独出现的 `--watch`。
- `logs` 和 `server [run]` 也接受单横线长选项和等号写法，两者都不接受位置参数。`logs` 会拒绝重复选项。`server run` 的 `run` 必须紧跟 `server`，服务端启动参数不含 `--json`。

### 输出格式

启停、诊断和协作命令通常将 JSON 写到标准输出，默认缩进两格，带 `--json` 时压成单行。对象含 `schema_version: 1` 和顶层 `command` 名，例如 `daemon status` 的 `command` 为 `daemon`。缺少的 `checks`、`warnings`、`errors` 会补成空数组。写入失败时会向标准错误输出 `output failed`，管道已关闭（`EPIPE`）时省略这条提示。

这些命令失败时，默认只在标准错误输出原因。带 `--json` 时，标准输出会得到单行 JSON，包含 `state: "error"` 和 `errors: ["<reason>"]`，以及版本、命令和空的 `checks`、`warnings`。版本查询、日志和常驻进程的输出见下方各命令的说明。

### 退出码

| 退出码 | 你可以怎样理解 |
| --- | --- |
| `0` | 命令成功或持续运行的命令收到 `SIGINT` / `SIGTERM` 后正常结束。`status` 返回 `running`、`degraded` 或 `unhealthy` 时也使用此码。 |
| `1` | Server 的参数检查、启动、监听、运行或关闭失败。内部诊断入口参数个数错误时也可能落到这里。 |
| `2` | 命令或选项无法识别，常见原因为 `unknown_command`、`invalid_options`。`daemon run` 也可能返回 `invalid_socket` 或 `invalid_server`。 |
| `3` | 命令执行失败，通常显示 `unavailable`。也可能给出更具体的原因，如 `invalid_home`、`home_unavailable`、`logs_unavailable`、`invalid_instance`、`server_unavailable`、`startup_cancelled`、`daemon_failed` 或 `shutdown_failed`。隐藏诊断和终端入口也使用此码。 |
| `4` | 生命周期锁或会话锁已被占用（`locked`）。内部持锁和数据库检查也可能返回此码。 |
| `5` | 内部检查发现数据库损坏，或无法核验进程并发信号。 |
| `6` | 只有顶层 `status` 报告 `stopped` 时使用。`daemon status` 和 `doctor` 没有这个退出码。 |

Server 或 Daemon 返回下列错误时，CLI 会显示具体原因，退出码仍为 `3`。其他业务错误，例如 `not_intervenable`、`capability_unavailable` 和 `task_cancel_pending`，会显示为 `unavailable`。

`unauthorized`、`not_ready`、`invalid_request`、`invalid_binding`、`conflict`、`request_conflict`、`expired`、`not_found`、`claim_outcome_unknown`。

### 常用环境变量

| 变量 | 什么时候用 |
| --- | --- |
| `CONNIE_HOME` | 指定本机数据目录，CLI 会转为绝对路径。默认是 `~/.connie`。给空字符串通常也用默认值，但 `logs` 会报 `home_unavailable`（退出码 `3`）。 |
| `CONNIE_SERVER` | 指定协作命令要连接的 Server 地址。未设置时，从 `$CONNIE_HOME/run/instance.json` 中的端口得到 `http://127.0.0.1:<port>`。 |
| `CONNIE_USER_TOKEN`、`CONNIE_WORKER_TOKEN`、`CONNIE_ROUTER_TOKEN` | 分别提供用户、Worker 和 Router 的 Bearer 凭据。用户命令使用已保存登录信息时，以保存的凭据为准。 |
| `CONNIE_SESSION_ID` | 选择本机会话，优先使用命令行的 `--session`。部分 Worker 命令在没有 Worker Token 时会据此选择本机会话。 |
| `CONNIE_SESSION` | 给直连 Server 的 Router 或 Worker 命令提供 JSON 上下文，支持 `space_id`、`worker_id`、`task_id`、`session_id`、`scope`、`evidence`、`seq`、`artifact_ids`。上限是 64 KiB，超长或格式错误返回 `invalid_options`。如果还传了 `--session`，它必须与其中的 `session_id` 一致。 |
| `CONNIE_SPACE_ID`、`CONNIE_TASK_ID` | 直连时补充空间或任务 ID。优先使用 `--space` 或 `--task`，其次读 `CONNIE_SESSION`，最后读这两个变量。 |
| `CONNIE_WORKER_ID` | 直连执行 `detach` 时，如果 `CONNIE_SESSION.worker_id` 为空，就用此值。 |

## 按要做的事找命令

下表省略共同的 `connie` 前缀。方括号表示可以省略的参数。上文的长选项命令都支持 `--json`。

### 受管生命周期、诊断与技能命令

| 你要做的事 | 命令和选项 | 行为 |
| --- | --- | --- |
| 启动本机实例 | `up [--port 1..65535] [--mock] [--router-backend app-server\|exec] [--foreground] [--force-skill] [--no-skill-sync] [--no-open]` | 在 `run/lifecycle.lock` 保护下准备目录和身份，启动或复用 Server 与 Daemon，随后输出实例状态。默认端口 `8787`、真实宿主和 `app-server` 后端。`--mock` 与 `--router-backend` 互斥，`--force-skill` 与 `--no-skill-sync` 互斥。默认安装技能，`--no-open` 是兼容开关。 |
| 只启动守护进程 | `daemon start`，选项和互斥规则同 `up` | 要求 Server 已通过 HMAC 健康校验，只启动或复用 Daemon。 |
| 停止本机实例或其中一个组件 | `stop [--component server\|daemon\|all]` | 默认停两者，先通过本机套接字请求 Daemon 退出，再向 Server 发带 HMAC 的停机请求。没有实例清单时仍可使用 `run/control.sock` 停 Daemon。成功返回 `state: "stopped"`。 |
| 只停止守护进程 | `daemon stop [--component <value>]` | 始终选择 Daemon。 |
| 看本机运行情况 | `status [--watch] [--worker <id>] [--intervene]` | 默认检查 Server 的 HMAC 健康响应和 Daemon 状态。指定 Worker 时用本机身份向 Daemon 查询。`--intervene` 需要 `--worker`，且不能与 `--watch` 共用，当前受控 Worker 无法介入。 |
| 只看守护进程状态 | `daemon status`，选项同 `status` | 只查询 Daemon。指定 Worker 时与 `status --worker` 相同。 |
| 检查本机数据目录 | `doctor`，选项同 `status` | 检查主目录和 `data/` 的权限，对已有的 `server.db`、`daemon.db` 做只读 `quick_check(1)`，并尝试写入临时库。实例清单没有受管端口时直接报告 `ready`，否则继续查运行状态。 |
| 看本机日志 | `logs [--component all\|server\|daemon] [--tail 0..100000] [--follow] [--json]` | 读取 `$CONNIE_HOME/logs/` 下的 `server.log`、`daemon.log` 及其 `.1` 轮转文件，并只输出允许公开的字段。Server 日志包含带 `provider` 的 IM 事件。默认读取全部组件、尾部 100 条。 |
| 查阅协作技能 | `skill show [--json]` | 直接输出内置 [collab](../../skills/collab/SKILL.md) 的 Markdown。JSON 模式返回 `skill` 和 `content`。无需启动服务或安装文件。 |
| 安装协作技能 | `skill install [--force]` | 写入 `$CONNIE_HOME/skills/collab/SKILL.md` 及 `$CONNIE_HOME/router-home/skills/collab/SKILL.md`。可自动更新已知的旧版原件。文件有本地修改时，必须传 `--force` 才会覆盖。 |

用 `up --foreground` 或 `daemon start --foreground` 时，命令在就绪后先输出一次状态，然后等终止信号。退出时只停止这次新启动的组件代次。带 `--watch` 的 `status`、`daemon status`、`doctor` 和 `context` 每秒输出一份状态，直到信号中断或查询失败。实例清单没有受管端口时，`doctor` 直接返回一次诊断结果。启停细节见[实例启停与门禁协议](daemon.md#实例启停与门禁协议connie-up--connie-stop)。

`logs` 默认先输出一行 `logs logs`，再逐行输出日志 JSON。快照带 `--json` 时输出一个对象，包含 `schema_version: 1`、`command: "logs"`、`state: "logs"`、`entries` 和空的 `checks`、`warnings`、`errors`。跟随模式每 250 ms 检查一次，以逐行 JSON 输出，带 `--json` 时每条增加版本和命令字段。字段规则见[状态查询、健康诊断与日志白名单](daemon.md#状态查询健康诊断与日志白名单)。

### 以用户身份登录、打开会话和审批

| 命令和选项 | 行为 |
| --- | --- |
| `login` | 用 Server 的 `GET /v1/collab/approvals` 验证凭据，再原子写入 `$CONNIE_HOME/user.json`（权限 `0600`），返回 `authenticated`。 |
| `session open --cwd <绝对路径> --tool codex` | 请本机 Daemon 在后台打开一个无窗的受控会话。 |
| `approvals setup` | 本机首次绑定审批通行密钥。只支持交互式浏览器绑定，链接有效期两分钟，不会替换已有凭据。 |
| `approvals list` | 向 Server 查询待审批的受控 Worker 创建请求。 |
| `approvals approve --binding-hash <64位小写十六进制> [--request-id <id>] <approval_id>` | 仅适用于独立部署的 Server。受管实例请打开 `status` 输出的 localhost 地址，用通行密钥批准。 |
| `approvals reject --binding-hash <64位小写十六进制> [--request-id <id>] <approval_id>` | 向 Server 提交拒绝决定及绑定哈希。 |

除 `login` 外，用户命令优先用 `user.json` 中保存的地址和 Token。已有目标地址与保存地址不一致时，命令会拒绝执行。没有保存的登录信息时，可用 `CONNIE_USER_TOKEN`。如果仍无 Token 且目标是本机受管 Server，CLI 会先通过 HMAC 校验 Server 身份，再读取 `config/identity.json` 中的本机用户凭据。`session open` 也需要用户凭据，但目标必须是本机受管实例，并且本机 Daemon 已配置。

### 让 Worker 或本机会话参与协作

| 命令和选项 | 行为 |
| --- | --- |
| `collab start --project-name <text> [--session <id>] [--request-id <id>] [--mode controlled\|cooperative] [--cwd <abs>] [--name <display>]` | 为本机会话发起协作。受控模式接受创建请求后返回 `wake_accepted`，默认请求 ID 为 `<session>:create`。 |
| `attach --space <id> [--mode controlled\|cooperative] [--session <id>] [--name <display>] [--cwd <abs>] [--request-id <id>]` | 把本机会话加入已有空间。受控模式默认请求 ID 为 `<session>:attach:<space>`。自主模式下，已经加入且参数一致时直接返回当前绑定。 |
| `inbox [--session <id>] [--item <item_id>] [--ack <item_id>] [--after <cursor>]` | 查看 Worker 收件箱、读取单条或确认已读。游标默认 `0`，必须非负。指定 `--ack` 时优先执行确认，确认请求 ID 为 `inbox:<id>`。 |
| `claim [--session <id>] [--request-id <id>] <task_id>` | 自主会话加入空间后可以认领任务，同一时间只能认领一个。认领结果不明时须用同一任务重试。 |
| `detach [--session <id>]` | 退出协作。受控会话由 Daemon 解绑并更新本地记录，请求 ID 为 `<attach_req>:detach`。自主会话须先处理待确认的认领，已退出时直接返回当前绑定，否则向 Server 申请退出并记录 `detached` 或 `detaching`。直连时按 Worker ID 退出。 |
| `context [--session <id>] [--watch]` | 查看空间上下文，可每秒刷新。受控会话问 Daemon，自主会话和直连调用向 Server 查询。 |
| `send [--space <id>] [--target router] --text <text> [--reply-to <work_id>] [--request-id <id>] --json` | 给 Router 发信。受控会话由 Daemon 转交，自主会话和直连调用向 Server 提交。 |
| `report [--session <id>] [--task <id>] [--seq <n>] [--summary <text>] [--evidence <json>] [--request-id <id>] [--state <值>] [--outcome <值>] <progress\|blocked\|result>` | 反馈进展、阻塞或结果。自主会话与直连的参数规则见下文。受控会话由宿主提供执行证据，不能用这条命令自报。 |
| `artifact add [--session <id>] [--request-id <id>] <file_path>` | 发布任务文件。自主会话需要先认领任务，直连时用 `CONNIE_SESSION.task_id` 或 `CONNIE_TASK_ID` 选择任务。受控会话不能用此命令上传。 |

`collab start` 和 `attach` 默认使用自主模式 `cooperative`。自主会话 ID 省略时生成 `cs_<32位十六进制>`，显式指定时须匹配 `^cs_[A-Za-z0-9_-]{1,80}$`。首次登记时，工作目录默认取当前目录，显式指定时须为绝对路径。显式传入 `--name` 时使用该名称。省略时优先按 `CODEX_THREAD_ID` 读取 Codex 会话索引中的名称，其次沿用已有本地绑定的显示名，新建或无可用名称时使用会话 ID。受控模式 `controlled` 需要通过 `--session` 或 `CONNIE_SESSION_ID` 指定已有会话，ID 须匹配 `^[a-zA-Z0-9_-]{1,100}$`，目录沿用已有会话。省略 `--name` 时可使用宿主已验证的 Codex 线程名称，并保留已登记的显式名称。无名称时沿用服务端工作台的受控成员显示回退。

自主会话的 `report` 只能针对已认领且匹配的任务，不接受 `--evidence`。如果指定 `--seq`，它必须等于本地记录的序号加一。只有 `result` 接受 `--outcome` 或 `--state`，取值为 `succeeded`、`failed`、`cancelled`。优先使用 `--outcome`，其次是 `--state`，默认 `succeeded`。`result` 会附上 `self_report` 证据和 `work_finished=true`。

直连的 `report` 要求 `--seq` 或 `CONNIE_SESSION.seq` 至少为 `1`。可用 `--evidence` 或 `CONNIE_SESSION.evidence` 提供合法 JSON，并通过 `CONNIE_SESSION.artifact_ids` 附带制品 ID。`--state` 和 `--outcome` 在这条路径上无效。

### 以 Router 身份协调空间

受管 app-server Router 的 Connie CLI 通过本机 Unix Socket 请求 Daemon 代办。Daemon 按活跃 Router 会话绑定项目，并管理发给 Server 的短时凭据。独立运行 Router CLI 时，仍可用目标地址、`CONNIE_ROUTER_TOKEN` 和空间 ID 直连 Server。每条都接受 `--space <id>`，省略时按上文的空间 ID 顺序取值。有任务参数的命令也可以从环境变量补齐任务 ID。

| 命令和其他选项 | 行为 |
| --- | --- |
| `space view` | 查看空间详情。 |
| `workers list` | 查看成员及能力。 |
| `collab log [--after CURSOR] [--limit N]` | 按游标顺序读取空间协作日志。翻页时使用上一页最后一条事件的 `cursor`。指定 `--after` 时默认返回最多 12 条，`--limit` 支持 1–100。省略两个参数时保留完整日志查询。 |
| `artifacts list` | 查看空间制品清单。 |
| `dispatch --worker <id> --instruction <text> [--request-id <id>]` | 派发任务。`CONNIE_SESSION` 必须提供 `scope`，缺少时返回 `invalid_options`。 |
| `steer [--task <id>] --instruction <text> [--request-id <id>]` | 给正在执行的受控任务发指导。 |
| `cancel [--task <id>] --reason <text> [--request-id <id>]` | 请求取消任务。 |
| `decision request --question <text> [--request-id <id>]` | 请用户做决定。 |
| `inbox [--space <id>] [--item <item_id>] [--ack <item_id>] [--after <cursor>]` | 用 Router 凭据分页读取项目收件箱、查看详情或确认已读。 |
| `send [--space <id>] --target <worker_id> --text <text> [--reply-to <work_id>] [--request-id <id>] --json` | 写入指定 Worker 的收件箱。服务端按认证主体填写发送者。 |
| `reply --message <id> --text <text> [--request-id <id>]` | 兼容 PMO 用户消息写回和存量 Worker 提问的一次绑定。后台 Router 的 PMO 回复由 Daemon 自动写回。 |
| `collab finish --summary <text> [--request-id <id>]` | 提交结案摘要并结束空间。顶层帮助只列出 `collab`。 |
| `worker spawn --role <role> --cwd <绝对路径> --tool codex --reason <text> [--request-id <id>]` | 申请创建受控 Worker，等待用户审批。 |

`send` 接受 `--text` 或唯一位置参数作为正文，两者必须二选一。`--target` 接受保留字 `router` 或 Worker ID（`^[a-zA-Z0-9_-]{1,100}$`），拒绝 `cs_*` 会话 ID。`--reply-to` 只记录引用。

只有 Worker 身份时可省略目标，默认发给 Router。只有 Router 身份时必须指定 Worker ID。两种身份都可用时，必须用 `--target router` 选择 Worker 身份，或用 Worker ID 选择 Router 身份。无可用身份时返回 `invalid_options`。绑定会话的发送方由 `CONNIE_SESSION_ID` 或宿主会话环境确定，显式 `--space` 须与绑定空间一致。

省略 `--request-id` 时每次调用都生成新 ID。需要幂等重试时，首次发信显式指定 ID，并以相同身份、目标和内容重用该 ID。

新信均返回独立的 `work_id`。使用 `inbox --item WORK_ID` 阅读并以 `inbox --ack WORK_ID` 确认已读。消息或旧答复中的 `item_id` 指向上文条目的 `work_id`，可以在多封新信中使用相同的 `--reply-to`。

### 元命令与进程入口

- `help`、`--help`、`-h` 显示命令摘要。`version [--json]` 显示版本号，默认是 `dev`，由发布脚本在构建时写入。带 `--json` 时输出单行 JSON，字段为 `schema_version` 和 `version`。这两类命令都直接在本机完成。
- `server [run] --listen <addr> --db <path> --artifacts <dir> --message-attachments <dir> --config <path> [--im-config-dir <dir>] [--managed-generation <id>]` 让当前进程运行协调服务端。`--message-attachments` 指定独立的聊天附件目录，当前仅持久化 PNG、JPEG、GIF、WebP 会话图片。`-h` 和 `--help` 会在标准输出显示用法。参数缺失或多出位置参数时会记录 `process.failed`（`reason="arguments"`）并退出 `1`。服务端通常把 JSON 日志写到标准错误，受管启动且设置日志路径时改写指定文件。受管模式启动时会等待标准输入的门禁字节，实例和代次标识各须为 64 位小写十六进制。详见[启动参数与受管门禁](server.md#启动参数与受管门禁)。
- `daemon [run] [--mock] [--managed] [--server <origin>] [--socket <path>] [--generation <id>] [--router-backend app-server|exec]` 让当前进程运行守护进程。默认后端是 `app-server`，默认套接字是 `$CONNIE_HOME/run/control.sock`，自定义路径的父目录也必须正好是 `$CONNIE_HOME/run`。未给 `--server` 时从实例清单取地址。带 `--managed` 时会等标准输入的 `0x01`，并要求 Server 地址为 `http://127.0.0.1:<port>`。进程使用 `umask(0077)`，日志写入 `$CONNIE_HOME/logs/daemon.log`，正常退出时标准输出没有 JSON。详见 [Daemon 主循环](daemon.md#daemon-主循环扫描对账恢复工作处理与出站队列)。

受管 Server 启动时会收到 `CONNIE_MANAGED_INSTANCE`、`CONNIE_MANAGED_LOG` 和 `CONNIE_HOST_MODE`，分别用于门禁与 HMAC 校验、指定受管日志路径（默认 `$CONNIE_HOME/logs/server.log`）和工作台 `/workbench/host.json` 的宿主模式。受管启动仅透传 `PATH`、`HOME`、`LANG`、`LC_ALL`、`LC_CTYPE`、`TERM`、`CONNIE_CODEX_BIN`、`DISPLAY`、`WAYLAND_DISPLAY`、`XDG_RUNTIME_DIR`、`DBUS_SESSION_BUS_ADDRESS`、`TMUX`。其中 `CONNIE_CODEX_BIN` 指定 Daemon 在真实模式下使用的 Codex 可执行文件，默认是 `codex`。

<a id="四类调用路由规则"></a>
<a id="cli-如何选择会话和服务端"></a>

## CLI 如何操作本地存量会话

自主模式的 `attach` 和 `collab start` 成功后在 `collaboration_instructions` 返回接入指令。在工作台接入且仅支持拉取的会话，首次成功读取 `inbox` 时也会收到该字段。仅确认已读不会消耗引导。已有 Codex 会话通过原生队列收到首次提醒。CLI 不修改个人 Agent 配置。

本地存量会话是已经在本机 Agent 中创建的会话。接入 Connie 项目后，可以回到原会话运行 `connie inbox` 查消息、用 `connie claim` 领取任务，再用 `connie report` 汇报进展或结果。

### 识别并接入会话

CLI 优先使用 `--session` 指定的会话 ID，其次读取 `CONNIE_SESSION_ID`。两者都未指定时，CLI 会尝试从原 Agent 会话提供的环境信息识别会话。也可以从其他终端用工作台给出的 ID 指定会话，例如 `connie inbox --session <id> --json`。

用 `connie attach --space <id>` 可以把当前会话接入已有项目，用 `connie collab start --project-name <text>` 可以从当前会话发起协作。这两个命令均可通过 `--tool` 指定 Agent 类型。CLI 在本机加锁保存会话与项目的绑定，由 Daemon 向 Server 提交登记。详见 [本机私有文件](storage.md#本机私有文件与磁盘制品实体)和[本地存量会话的接入与协作](daemon.md#本地存量会话的接入与协作)。

### 在会话中协作

| 要做什么 | CLI 如何处理 |
| --- | --- |
| 查消息、看项目上下文、发信或退出 | 从 Daemon 取得短时成员凭据，再向 Server 发请求。 |
| 认领任务 | Daemon 核对工作目录存在且与登记一致，再向 Server 提交认领。实际命令权限由原 Agent 会话的沙箱和审批策略决定。 |
| 汇报进度和结果、上传文件 | 从 Daemon 取得当前任务的短时凭据，再向 Server 发请求。 |

短时凭据仅用于当次请求。Server 返回 `401`，或在 `403` 响应中通过 `X-Connie-Credential-Stale: true` 标记凭据失效时，CLI 会刷新凭据并重试一次。

### 认领或汇报中断后怎么继续

**认领任务**时，CLI 先保存任务和请求 ID，再请 Daemon 发起认领。第一次就连不上 Daemon，或 Daemon 明确拒绝认领时，CLI 清除待确认记录。Daemon 表明本次请求尚未发出时，首次尝试可以清除记录，后续尝试还需确认 Server 返回了任务不存在（`404`）。结果仍无法确认时，CLI 保留原记录。再次认领同一任务会沿用原请求 ID，直到结果明确后才能认领其他任务或退出。

**汇报任务**时，CLI 先保存报告和序号。Server 确认已处理到该序号后，CLI 才清除待发送报告并更新本地序号。最终结果确认后，CLI 清除当前任务和认领 ID。如果会话正在退出，这时完成退出。

## CLI 如何访问 Connie 服务端

登录、审批与独立运行的 Router CLI 会直接请求 Server 的 `/v1/collab/*`，并使用相应角色的凭据。受管 Router 在自己的会话里运行 `connie inbox --space <id> --json` 时由本机 Daemon 代理。Worker 设置 `CONNIE_WORKER_TOKEN` 后，也可直接执行 `context`、`send`、`detach`、`report` 和 `artifact add`。

直连的 HTTP 请求超时为 15 秒，客户端禁用代理、压缩和重定向。支持 `--request-id` 的命令可指定写请求的 ID，省略时由 CLI 生成。详见[服务端协作协议](server.md#协作协议面v1collab-与-v1collabworkbench)。

### 管理本机运行的 Connie

`connie status` 和 `connie stop` 从本机实例文件找到服务进程和地址，分别请求 Server 的 `/healthz` 和 `/_connie/shutdown`。需要操作本机会话或 Daemon 时，CLI 用本机用户凭据通过 Unix Socket 发送控制请求，此时 Server 地址须与本机实例一致。详见[本机控制通道](daemon.md#本机控制通道unix-socket)。

## 输出和文件上传的保护

CLI 读取协作接口的 JSON 响应时，单份响应上限是 4 MiB，并保留整数精度。输出前会递归移除名为 `token`、`approval_ticket`、`attach_proof`、`lease` 的字段，并将字符串中的当前请求 Token 和匹配的 Bearer 凭据换成 `[redacted]`。这也适用于自主会话直接请求 Server 的 JSON 输出。本机套接字返回的数据由 Daemon 控制。

`artifact add` 只接受不超过 32 MiB 的普通文件。CLI 不会跟随作为上传目标的符号链接，打开后还会复查文件身份和读取大小。检查目录归属时，会看传入路径和解析符号链接后的实际位置，也会检查 Connie 主目录的实际位置。

- `$CONNIE_HOME/config/`、`sessions/`、`router-home/` 和 `worker-home/` 下任意深度的文件都会被拒绝。
- 在 `run/`、`runtime/` 下的任意深度，或在主目录的首级路径段，遇到以下名字会拒绝上传，比较时忽略大小写。`auth`、`auth.json`、`credential`、`credentials`、`credential.json`、`credentials.json`、`daemon-token`、`daemon-token.json`、`connection.json`、`daemon.json`、`user.json`。
- 已知私有文件的硬链接也会被识别。检查范围包括主目录下的 `user.json`、`daemon.json`、身份和 Server 配置、实例清单、Router 和 Worker 的 `auth.json` 与 `config.toml`、主目录及 `run/`、`runtime/` 中的 `daemon-token`、新旧会话目录中的 `binding.json`，以及 `~/.codex/auth.json`。工作区 `$CONNIE_HOME/data/workspace/` 内的正常业务文件可以上传。

上传分两步。CLI 先向 `/v1/collab/spaces/{space}/tasks/{task}/artifacts` 发 POST，登记元数据和 `application/octet-stream` 类型。文件的 SHA-256 十六进制值同时用作 `artifact_id` 和 `hash`。再向同一路径下的 `{artifact_id}` 发 PUT 上传原始内容，该响应上限为 64 KiB。成功后返回 `state: "published"` 和 `artifact_id`。自主会话两步都使用任务凭据，认证失效时按前述规则刷新并重试一次。

<a id="隐藏内部诊断仅测试覆盖与兼容入口"></a>

## 日常用不到或当前不可用的入口

### 隐藏的内部诊断

以下六项不出现在帮助中。诊断入口要求一个诊断选项和一个值，前置 `--json` 会多出一个参数并落入 Server 参数检查，退出 `1`。在 `server` 后恰好传一个诊断选项和一个值也会进入同一个处理分支。除持锁成功会输出 `locked` 外，其余诊断没有标准输出。

| 入口 | 行为和退出码 |
| --- | --- |
| `--check-pidfd <arg>` | 参数值仅作占位。Linux 检查是否支持 `pidfd_open` 和 `pidfd_send_signal`，返回 `0` 或 `3`。macOS 返回 `3`。 |
| `--signal-managed <pid,boot_id:start_time,cmdline_sha256,SIGTERM\|SIGKILL[,expected_arg]>` | Linux 核对进程启动标识、命令行哈希及可选参数，再用 pidfd 发信号。进程已退出或发送成功返回 `0`，失败返回 `5`。macOS 返回 `5`。 |
| `--check-sqlite <path>` | 检查数据库及其 `-wal`、`-shm`、`-journal` 文件的私有权限，并做只读 `quick_check(1)`。正常返回 `0`，被锁返回 `4`，损坏返回 `5`，其他错误返回 `3`。 |
| `--probe-sqlite-write <dir>` | 在目录里建临时库、写表并复查，返回 `0` 或 `3`。 |
| `--check-config <path>` | 验证服务端配置 JSON，返回 `0` 或 `3`。 |
| `--hold-lock <path>` | 取得锁后输出 `locked`，等标准输入关闭后返回 `0`。锁冲突返回 `4`，其他错误返回 `3`。 |

### 当前用不了的终端功能和无效参数

- 隐藏入口 `worker-terminal <socket_path>` 要求恰好一个 Unix Socket 路径，标准输入和输出都要连接终端，套接字权限须为 `0600`。通过检查后发送 `0x01` 并双向转发输入输出，失败时静默返回 `3`。生产启动路径只创建后台无窗的受控 Worker，因此没有生产调用方。终端发现、启动和接管的部分逻辑只有单元测试覆盖，入口本身没有直接单测。详见 [Daemon 如何运行 Codex](daemon.md#daemon-如何运行-codex)。
- `status --worker <id>` 可以查看 Worker 状态。Codex 拒绝接回旧线程时，状态为 `unknown`，原因字段为 `worker_resume_rejected`。`status --worker <id> --intervene` 及 `daemon status`、`doctor` 的同类调用可以向 Daemon 发介入请求。当前受控 Worker 的介入请求返回 `409 not_intervenable`，CLI 显示 `unavailable` 并退出 `3`。
- `up --no-open` 和 `daemon start --no-open` 是兼容开关。当前没有自动打开浏览器的行为，此开关无效果。
- `daemon stop --component <value>` 接受任意非空值，但实际总选 `daemon`。直连执行 `report` 时，`--state` 和 `--outcome` 不会发给 Server。受控模式使用 `attach` 或 `collab start` 时，`--cwd` 和 `--name` 不会发给 Daemon。

## 未决事项

1. `approvals list` 直接查询 Server。Daemon 已实现的 `approvals` 控制操作是否保留或复用仍待确认。见 [Daemon 控制入口](../../internal/local/daemon/run.go)和[协作命令](../../internal/cli/collaboration.go)。
2. 生命周期代码直接调用存储和进程检查，仓库的生命周期代码、脚本和测试均未以子进程调用六个隐藏诊断入口。是否继续维护这些入口仍待确认。见 [CLI 入口](../../internal/cli/cli.go)和[诊断实现](../../internal/server/managed.go)。
3. `CONNIE_HOME` 显式为空字符串时，`logs` 报错，其他常规命令回退到默认目录。是否统一仍待确认。见 [日志命令](../../internal/cli/logs.go)和[主目录解析](../../internal/cli/home/instance.go)。
4. CLI 目前只直接显示九种业务错误。是否扩展到 `not_intervenable`、`capability_unavailable`、`task_cancel_pending` 等仍待确认。见 [CLI 错误处理](../../internal/cli/native.go)。
5. `--no-open`、`worker-terminal` 和 `--intervene` 后续是否接入可用功能或清理仍待确认。`--no-open` 仍由集成测试传入。见 [生命周期测试](../../tests/integration/lifecycle_test.go)、[终端实现](../../internal/local/host/terminal.go)和[Worker 介入实现](../../internal/local/daemon/worker.go)。
