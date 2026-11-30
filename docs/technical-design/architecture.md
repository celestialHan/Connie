# Connie 在两端保留各自的执行事实

## 授权、进度和结果必须能对应到同一任务

[产品设计](../product-design/PRODUCT_DESIGN.md)要求用户知道谁获准执行、任务是否结束、结果回到哪里。Server 管理授权来源、派发和结果视图。Go Daemon 管理本地启动和执行证据。执行 Agent 承担实际工作。两端以任务标识、内容摘要和连续事件水位对账。用户看到完成前，Server 必须收到与该执行匹配的证据。

**目标层。** 同一套 Connie 支持个人和团队两种部署目标。个人 Server 连接所有者自己电脑上的一个或多个 Agent。共享 Server 连接不同团队成员的 Agent，供成员协作。两种部署的差别在权限和数据共享边界。共享 Server 权限模型尚未实现。当前运行证据限于本地回环合成链路。

本文用「现行」指可从当前源码确认的行为。「历史」用于旧设计和已有运行记录。「设计未落地」指未由当前链路提供的能力。「未验证」指没有对应运行证据。

## 协调端和执行端通过接口通信

```mermaid
flowchart LR
  F["飞书生产渠道（未接通）"] -.-> S
  subgraph C["协调信任域：v0.12 的开发机"]
    S["Go Server"]
    DB[("Server SQLite")]
    SD["Server 制品目录"]
    UI["观察页与独立策略"]
    S --- DB
    S --- SD
    UI -. "同源只读，需启用策略" .-> S
  end
  subgraph E["执行信任域：v0.12 的用户电脑"]
    D["Go Daemon"]
    LD[("本地 SQLite")]
    AD["本地制品目录"]
    A["执行适配器"]
    D --- LD
    D --- AD
    D --> A
    A --> M["mock 或 Codex 宿主"]
  end
  D -->|"协作 HTTP：工作、认领与回执"| S
```

| 组件 | 现行职责 | 实现入口 |
| --- | --- | --- |
| Go Server | 按来源和登记授权接纳任务。模拟 Router 保留原目标。Server 保存确认、派发资格、连续事件和回复记录。 | [启动入口](../../server/cmd/connie/main.go)、[HTTP 路由](../../server/http.go)、[任务逻辑](../../server/task.go) |
| Go Daemon | 分页轮询协作工作，持久化工作和认领，调用宿主并补报原始事件。 | [CLI](../../server/internal/cli/cli.go)、[Daemon](../../server/internal/daemon/daemon.go) |
| 宿主适配器 | 显式 mock 生成合成证据。真实宿主使用私有 stdio RPC 或显式选用的 Router exec。 | [宿主实现](../../server/internal/host/host.go)、[任务协议](#信封保留业务身份和执行目标) |
| 观察界面 | 同源读取独立观察接口。启用需要可信宿主注入策略。观察只查询生产来源；当前可执行文件未注入策略。 | [产品设计](../product-design/PRODUCT_DESIGN.md)、[页面说明](../../web/README.md)、[观察服务](../../server/OBSERVER.md) |

**部署边界。** Connie 技术设计 v0.12 给出开发机协调、用户电脑执行的拓扑，替代 v0.11 的同机假设。v0.12 的主控 Agent 负责协调，执行 Agent 负责本地操作。当前模拟 Router 只是 Server 内透传。即使两端同机安装，协议也只交换信封和制品字节。双方不共享数据库或文件路径，也不做跨库事务。

**运行证据。** 进程内 Go 测试覆盖合成协作与恢复，无 Node 黑盒测试覆盖受管生命周期及 Server 单端重启。真实 Codex、Compose 和生产飞书单独验证。见[运行说明](#go-单二进制运行说明)。

## Router 与 Worker 的协调边界

Server 持久化空间、任务、认领及审批。Daemon 通过 HTTP 拉取工作并对接受信宿主。每条协作流关联一个 Router 会话，Router 使用独立家目录与工作目录。显性 Worker 通过会话桥挂载，新 Worker 的启动须经明确批准并消费启动资格。用户态 CLI 通过本机控制通道查询状态或请求介入。F1 模拟 HTTP 接口保留在 Server。协作运行时已跑进程内 L1 mock，真实 Codex 待 L2。

## 业务关系按存储所有权落地

Server 保存空间、成员、审批、任务和认领。Daemon 在独立 SQLite 中保存收到的工作、启动边界、原生证据和待发回执。两个数据库通过 task、claim 和 session 标识对应。F1 的任务、事件与制品表独立于协作记录。字段、索引和迁移见[存储](storage.md)。

```mermaid
erDiagram
  COLLAB_SPACE ||--o{ COLLAB_WORKER : "成员"
  COLLAB_SPACE ||--o{ COLLAB_TASK : "任务"
  COLLAB_TASK ||--o{ COLLAB_CLAIM : "认领"
  COLLAB_CLAIM ||..o| COLLAB_QUEUE : "本机 claim ID"
  COLLAB_QUEUE ||..o{ COLLAB_OUTBOX : "待发回执"
```

## 信封保留业务身份和执行目标

现行版本为 `1`。[任务模式](../../contracts/v1.schema.json)定义 `dispatch`、`confirmation`、`cancel_request`、`status`、`result`、`artifact_manifest`、`sync` 七种信封。信封含 `version`、`type`、`message_id` 和 `payload`。业务载荷使用 `task_id`、`idempotency_key` 和 `content_hash`。Go Server 拒绝不合规 JSON，核对类型与[规范化摘要](../../tests/integration/canonical-hash.mjs)。摘要绑定执行目标、指令、输入制品与执行约束。确认摘要另绑定任务与期限。

目标由 `executor_id`、`agent_id` 和模式标识。`bind_existing` 要求指定原生线程并核对能否安全接入。`create_managed` 表达显式新建，派发不预填线程。两者都保留原始目标快照。执行回报另带实际 `threadId` 和 `turnId`。取消引用原目标，由执行端查实际映射。

## HTTP 入口按作用域返回明确回执

现行接口见 [HTTP 处理器](../../server/http.go)。任务查询和轮询使用 GET，业务信封使用受限 JSON。错误返回 `code` 和 `message`。路径中的 ID 按单个段编码，服务端对分段后的值解码一次。

| 方法与路径 | 前置与成功含义 |
| --- | --- |
| `GET /healthz` | 公开。数据库探测和制品探针成功后返回 200 与 `{"ok":true}`。 |
| `POST /fixture/feishu`、`GET /fixture/tasks/{id}` | 只在模拟开启时接受 fixture Bearer。前者接纳派发、确认和取消。提交成功或读回时返回 200 和任务视图。 |
| `GET /v1/poll?executor_id=ID&agent_id=ID` | 执行端 Bearer 绑定登记组合。两个查询键各一次。200 返回 `messages`，按任务 ID 排序，同任务先派发再取消。读取不消费消息。非模拟模式下合法轮询返回空。 |
| `POST /v1/events` | 按持久任务验证归属。接收状态、结果或对账快照。提交成功返回 200 和 `last_event_seq`。 |
| `POST /v1/artifacts/manifest` | 执行端先提交清单。落库成功返回 204。 |
| `PUT /v1/artifacts/{task_id}/{artifact_id}` | 执行端提交 `application/octet-stream` 字节。验证和发布成功返回 204。 |
| `GET /v1/artifacts/{task_id}/{artifact_id}` | 执行端读取已发布字节。200 返回已保存的媒体类型和长度。 |
| `/observe/v1` 及其子路由 | 独立观察策略和会话。观察 cookie 不能用于业务或 fixture 路由。详见[观察说明](../../server/OBSERVER.md)。 |

执行端 Bearer 不能调用 fixture 入口。关闭模拟时 fixture 返回 404，已保存的合成任务也不可经执行接口访问。JSON 信封上限 1 MiB，ID 或引用上限 1 KiB。

| 状态码 | 当前错误代码及含义 |
| --- | --- |
| 400 | `invalid_request` 请求结构、查询或路径不合法。 `unsupported_version` 不支持该版本。 |
| 401、403 | `unauthorized`。分别对应缺少有效认证和已认证但越权。 |
| 404、405 | `not_found` 资源不可访问或不存在。 `method_not_allowed` 方法错误。 |
| 409 | `hash_conflict` 固定摘要不一致。 `conflict` 重放冲突、缺序或非法转换。 `not_ready` 缺前置条件。 |
| 410、413、415 | `expired` 确认已过期。 `too_large` 超过字节限制。 `unsupported_media_type` 类型或编码不受支持。 |
| 422、503 | `invalid_hash` 摘要或长度核对失败。 `unavailable` 存储不可用等暂时失败。 |

来源为 [errors.go](../../server/errors.go)。观察接口有独立错误语义。

## 执行状态、用户选择和交付分别推进

`accepted` 表示执行端已持久接收。`running` 需要实际轮次绑定和启动证据。`unknown` 表示当前证据不足。`succeeded`、`failed`、`cancelled` 需要有效终态证据。运行中的取消请求和中断回执不能写成终态。未启动且已撤销启动资格使用 `start_revoked`。确认状态另记为 `none`、`pending`、`approve`、`deny` 或 `expired`。回复状态另记为 `none`、`sent` 或 `unknown`。同一匹配终态的状态事件后可以接结果；不同终态、第二个不同结果或缺序事件返回冲突。见[事件处理](../../server/events.go)和[恢复](recovery.md)。

连接内用认证身份和 `message_id` 检查同标识内容冲突。换连接后业务去重仍依赖当前任务下的类型和 `idempotency_key`，并校验原内容。状态和结果从序号 1 开始连续保存。Server 在提交后返回当前连续 ACK 水位。执行端只清理该水位及之前的出站事件。发送结果不明时原样重传，不能为重传改序号或幂等键。

`sync` 携带本地快照序号和已知的连续水位。它不消耗事件序号。若快照领先，Server 只按已有前缀给 ACK，不能用快照填补缺口或推进终态。执行端补发原事件，并验证水位不越过已生成的序号。Server 在首个结果事务记模拟回执；重放抑制第二次回复。见 [HTTP 幂等与回执](../../server/http.go)、[任务记录](../../server/store.go)、[事件判断](../../server/events.go)。

## 主链路在持久提交后确认

```mermaid
sequenceDiagram
  participant R as Router
  participant S as Go Server
  participant D as Go Daemon
  participant H as 受控宿主
  R->>S: 派发任务
  D->>S: 分页读取 /v1/collab/daemons/:daemon/work
  S-->>D: 工作项、活动认领及完整扫描水位
  Note over D: 持久化工作与本机 claiming 状态
  D->>S: 认领任务或重放原认领
  S-->>D: 确认认领，或返回当前取消状态
  alt 可启动
    D->>S: 获取绑定任务的凭据
    Note over D: 持久化 starting
    D->>H: 启动原生轮次
    H-->>D: 轮次身份及后续停止证据
  else 已取消且从未启动
    Note over D: 保存 not_started 结算
  end
  D->>S: 按 claim 序号补报事件
  S-->>D: 事务提交后确认水位
```

已有 Codex 会话的自主协作经私有 IPC 登记，成员自己认领并汇报。该模式使用成员自报，适用规则见[已有会话自主协作](router-local-collab.md#已有会话自主协作)。

## 重开恢复传输和证据

Daemon 从最后完整水位扫描，按原认领和出站序号重放。启动结果不明时，使用匹配的宿主证据进行对账。证据不足的任务保留 `unknown`。已持久化且匹配原轮次的终态可继续补报。连续确认水位决定哪些出站记录可清理。详见[恢复](recovery.md)。

## 身份、数据和诊断各有边界

| 规则 | 现行约束 | 未落地或未验证 |
| --- | --- | --- |
| 接纳授权后才派发 | Server 先验证凭据作用域和执行端、Agent 的登记组合。fixture Bearer 只进合成入口，执行端 Bearer 只进执行接口。待确认任务绑定原来源、目标、内容和期限，匹配并提交后才取得派发资格。 | 生产飞书入口与卡片回调未接通。v0.12 两机 WSS、HTTPS 及相应认证尚未落地验证。 |
| 执行和成果披露分别授权 | 任务创建使用预登记的模拟 `reply_ref`，结果提交只记录模拟发送结果。见[任务创建](../../server/task.go#L156-L159)和[结果记录](../../server/events.go#L60-L76)。 | 历史取舍见 Connie 技术设计 v0.11 §4.3 和 v0.12 §5.2 至 §5.4。允许 Agent 执行任务，不授予向原请求者或第三方披露成果或本地文件的权限。历史个人版默认先将结果交给所有者，再由所有者决定是否分享。团队共享 Server 的受众和分享策略尚未实现。 |
| 观察权限不通用 | 自定义可信宿主可注入独立观察策略。观察接口使用独立 cookie，并按生产来源投影数据。业务和合成路由拒绝携带观察 cookie 的请求。 | 当前可执行文件未注入观察策略。观察生产来源尚未接通。 |
| 两端各管本地数据 | 两个信任域有独立 SQLite 与制品目录。`task_id` 是业务关联。文件路径和数据库均不跨端共享。制品经受限接口传递，清单和字节按任务归属校验。Server 验证长度、SHA-256 和配额后发布，`storage_key` 定位 Server 文件。`local_ref` 只作执行端引用。Server 限制根内读取及普通文件。CLI 发布时校验普通文件身份并拦截受管凭据。 | 原生制品按设计保持 `not_connected`。真实 app-server 协议及两机数据隔离未运行验证。 |
| 日志只为诊断关联 | 选择固定事件、原因与允许字段。禁止记录凭据、原始错误、请求正文、文件字节和本地路径。两端使用原 UTF-8 标识摘要关联状态和 ACK。持久记录独立于日志。 | Go 未实现日志写失败计数、背压或退出排空。生产负载下的日志保留仍待验证。 |

详细规则见[日志](logging.md)、[存储](storage.md)、[任务协议](#信封保留业务身份和执行目标)、[恢复](recovery.md)和[观察服务](../../server/OBSERVER.md)。代码评审按[仓库开发指南](../../AGENTS.md)核对敏感字段、授权和证据。

## 按实际改动进入对应设计

1. 接入执行 Agent 时，从 [产品设计](../product-design/PRODUCT_DESIGN.md)确认职责。从 [任务协议](#信封保留业务身份和执行目标)检查执行端登记、目标模式、消息和适配器证据，从 [存储](storage.md)确认记录所有权。新真实适配器需验证隔离、原生标识和可查询证据。实现时先用合成配置登记执行端和 Agent，匹配目标、范围和输入，再核对有据的运行、终态和制品回报。接入真实适配器需另外确定受信能力证据、排他和断线核对方式。
2. 改恢复时，先读[恢复](recovery.md)的提交边界和禁止重启规则，再查[存储](storage.md)的事务与[任务协议](#信封保留业务身份和执行目标)的水位。既有断言见 [server_test.go](../../server/server_test.go) 与 [Daemon 恢复测试](../../server/internal/daemon/recovery_test.go)。
3. 查技术约束时读[决策约束](decisions.md)与[任务信封模式](../../contracts/v1.schema.json)。观察相关改动读[产品设计](../product-design/PRODUCT_DESIGN.md)及[观察服务](../../server/OBSERVER.md)。评审使用[仓库开发指南](../../AGENTS.md)。

生产飞书、观察策略接入、两机传输、真实 app-server 协议和原生制品均有独立边界。原生制品按设计保持 `not_connected`。受控冒烟设计为启动一次真实 Codex 模型轮次，现有记录未在获准宿主机执行。架构或证据变化时更新本页及相关专题。

## 受管本机部署

发行包在根目录提供零 CGO 的 Go 可执行文件 `connie`，内嵌工作台、观察资源及协作 Skill。目标为 Darwin 和 Linux 各自的 `amd64`、`arm64`。Shell 安装器根据系统与架构从 GitHub Release 的 `SHA256SUMS.txt` 选择唯一归档并校验 SHA-256，也接受显式指定的本地归档及摘要。通过归档成员、文件清单和发行元数据校验后，安装器把可执行文件发布到 `$CONNIE_HOME/bin/<version>/connie`。PowerShell 安装器在默认 WSL 2 发行版内调用同一 Shell 安装器，后续命令在 Linux shell 内运行。

默认家目录为 `~/.connie`。目录使用 `0700`，凭证、配置、运行记录和日志使用 `0600`。初始化只生成用户和 Daemon 控制身份。Server 按现有注册格式保存其摘要。Daemon 初始授权目录限于 `data/workspace`，动作限于 `edit`，Router 与 Worker 仍需经过现有绑定和短时签发流程。现有旧版 CLI 登录文件如未关联受管身份，应使用独立的 `CONNIE_HOME` 启动。Daemon 通过受鉴权 IPC 提供协作和管理控制。`up` 默认使用真实宿主，显式 `--mock` 使用独立的 Connie 状态目录。Router 与 Worker 分别使用 `router-home` 和 `worker-home`，各自由用户独立通过 Codex 登录。缺少先决条件时保留核心服务并返回对应降级原因。

受管 CLI 从统一包启动同一 Go Server 和协作 Daemon，分别使用独立 SQLite 文件。鉴权健康挑战负责实例归属检查，已有用户控制 IPC 负责 Daemon 就绪验证。外部 Agent 的宿主桥继续按独立能力检测。

阶段 2A 的协作宿主由本地 Daemon 注入。分页工作先持久接收，宿主回执、结果摘要及停止证据各有独立提交路径。Server 重启后的运行资格依赖仍在跑的宿主证据。宿主与协调器的回调边界见 [Router 本地协作设计](router-local-collab.md#阶段-2b-宿主接入点)。

真实协作宿主由 `connie up` 装配。Router 在隔离配置和受管工作目录中启动。Worker 的 Codex 进程由私有终端桥控制，模型通过窄职责工具调用协作 API。Worker 工作区访问经桥检查授权，进程和线程使用经核对的批准目录。角色凭据在调用时从 Daemon 获取并保存在 CLI 调用上下文。显式 mock 使用单独的状态目录。

真实宿主把 Worker 原生停止证据与待补报摘要写入本地 SQLite，协调器负责恢复报告所需的任务凭据。回环工作台写入要求同源 Origin 与 JSON，并拒绝跨站 Fetch Metadata 和观察 cookie。


## Go 单二进制运行说明

`connie up` 默认启动独立 Go Server 和 Go Daemon 进程。短生命周期 CLI 通过私有 Unix Socket 请求本地认证操作，通过角色凭据调用协作 HTTP API。Server 代次变化后，CLI 或 Daemon 可按原登记和成员代次向当前 Server 续签，无需等待轮询。触发条件和重放规则见[协作恢复](recovery.md#协作恢复)。

### 启停、诊断与安装后的 Skill

`connie up` 默认监听 `127.0.0.1:8787`。`--port N` 在成功后保存端口。已有活跃实例使用不同端口、发行版本或运行模式时，先用 `connie stop` 结束该实例。默认后台运行。`--foreground` 等待信号，退出时按 Daemon、Server 的顺序停机。无图形会话或浏览器失败时，地址仍可手工打开。`--no-open` 和 `--json` 跳过浏览器。

`connie status` 检查实例及组件状态。`connie logs --component server|daemon|all --tail N` 查看最近日志，默认 100 行，`--follow` 持续读取。`connie doctor` 检查制品、目录、SQLite、端口、Agent CLI、Router 登录及 Skill。`connie stop` 保留数据库和凭证。旧角色命令仍由协作 CLI 处理，已有协作登录环境保留原裸 `status` 语义，`daemon status` 明确访问协作控制通道。

管理命令可加 `--json`。非流式输出一个版本化对象。跟随日志逐行输出 JSON。退出码为 0 成功或软降级、1 内部错误、2 参数错误、3 硬依赖或配置错误、4 端口或实例冲突、5 启停或健康故障、6 状态为已停或异常。回环工作台打开即加载项目和审批。CLI 用户凭证从私有的 `CONNIE_HOME/user.json` 取用。

已有 Codex、Cursor、Claude 家目录才参与同步。受管目录为对应的 `skills/connie-collab/`。元数据记录模板版本、包版本及文件摘要。用户修改或缺少元数据时默认保留原文件。`--force-skill` 先备份自定义受管文件。`--no-skill-sync` 停用当次同步，已安装文件保留。停机或删除发行版本目录也保留宿主 Skill。需要清除时，先用元数据与当前摘要核对归属，再移除对应受管文件。保留修改文件和备份。

升级前先停止旧实例，保留原状态目录。

### 从源码启动与验证

```sh
CGO_ENABLED=0 go build -mod=readonly -trimpath -o /tmp/connie ./server/cmd/connie
export CONNIE_HOME="$HOME/.connie-test"
/tmp/connie up --mock --no-open
/tmp/connie login
/tmp/connie collab start --session cs_review --cwd "$CONNIE_HOME/data/workspace" --goal "Review the project"
/tmp/connie inbox --session cs_review
/tmp/connie stop
```

真实模式通过私有 app-server stdio RPC 核验线程策略和批准目录。Router 可显式使用 `--router-backend exec`。Worker 通过 `session open --tool codex --cwd PATH` 或经用户批准的 spawn 启动。进程与原生线程使用同一批准目录，线程返回不同目录时启动失败。终端建立连接后可用 `delegate`、`takeover` 和 `start GOAL`。执行证据来自匹配的原生线程与回合。中断返回代表请求受理，匹配的原生终态才可提交停止证据。

可通过[打包脚本](../../scripts/build-release.sh) 构建发行归档。[Go 黑盒测试](../../tests/integration/lifecycle_test.go) 在隔离 PATH 中验证本机命令及 Server 单端重启。[安装测试](../../tests/integration/install-script.test.mjs) 打包并执行安装后的原生二进制。

Go 测试覆盖合成 RPC、Unix Socket 认证、SQLite 状态、cooperative 自报和 Server 与 Daemon 离线对账。黑盒生命周期需要 TCP 回环，真实 L2 另需具备授权的 Codex 登录和可见终端。受限环境中的跳过不能作为发布放行证据。
