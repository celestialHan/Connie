# Connie 在两端保留各自的执行事实

## 授权、进度和结果必须能对应到同一任务

[产品设计](../PRODUCT_DESIGN.md)要求用户知道谁获准执行、任务是否结束、结果回到哪里。Server 管理授权来源、派发和结果视图。Node daemon 管理本地启动和执行证据。执行 Agent 承担实际工作。两端以任务标识、内容摘要和连续事件水位对账。用户看到完成前，Server 必须收到与该执行匹配的证据。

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
    D["Node daemon"]
    LD[("本地 SQLite")]
    AD["本地制品目录"]
    A["执行适配器"]
    D --- LD
    D --- AD
    D --> A
    A --> M["fake 或受控 stdio 路径"]
  end
  D -->|"当前代码：HTTP 轮询、事件、制品"| S
```

| 组件 | 现行职责 | 实现入口 |
| --- | --- | --- |
| Go Server | 按来源和登记授权接纳任务。模拟 Router 保留原目标。Server 保存确认、派发资格、连续事件和回复记录。 | [启动入口](../../server/cmd/connie-server/main.go)、[HTTP 路由](../../server/http.go)、[任务逻辑](../../server/task.go) |
| Node daemon | 主动轮询。持久接收整批消息。验证输入，领取启动资格，再调用适配器。保存出站事件并据水位补报。 | [CLI](../../local/cli.mjs)、[daemon](../../local/daemon.mjs) |
| 执行适配器 | 当前 CLI 只启用 `fake`。受控宿主用私有 stdio 与 Codex app-server 通信，候选映射和准入范围见协议页。 | [fake](../../local/fake.mjs)、[受控宿主](../../local/controlled-host.mjs)、[协议](protocol.md) |
| 观察界面 | 同源读取独立观察接口。启用需要可信宿主注入策略。观察只查询生产来源；当前可执行文件未注入策略。 | [产品设计](../PRODUCT_DESIGN.md)、[页面说明](../../web/README.md)、[观察服务](../../server/OBSERVER.md) |

**部署边界。** Connie 技术设计 v0.12 给出开发机协调、用户电脑执行的拓扑，替代 v0.11 的同机假设。v0.12 的主控 Agent 负责协调，执行 Agent 负责本地操作。当前模拟 Router 只是 Server 内透传。即使两端同机安装，协议也只交换信封和制品字节。双方不共享数据库或文件路径，也不做跨库事务。

**运行证据。** 已有证据限于本地回环模拟。真实 Go HTTP 服务和 Node `fake --once` 完成合成链路，并在 Server 重开后读回同一任务。回复是模拟回执。生产飞书独立于执行链路，当前尚未接通。v0.12 提议的两机 WSS 与 HTTPS 部署尚未落地，未验证。Compose 仅经静态审阅。当前运行入口和历史证据范围见[仓库说明](../../README.md)。

## Router 与 Worker 的协调边界

Server 持久化空间、任务、认领及审批。Daemon 通过 HTTP 拉取工作并对接受信宿主。每条协作流关联一个 Router 会话，Router 使用独立家目录与工作目录。显性 Worker 通过会话桥挂载，新 Worker 的启动须经明确批准并消费启动资格。用户态 CLI 通过本机控制通道查询状态或请求介入。旧模拟执行链路保持原 HTTP 轮询与 fake 适配器。协作运行时已跑进程内 L1 mock，真实 Codex 待 L2。

## 业务关系按存储所有权落地

任务关联一个登记的执行目标。目标由执行端与 Agent 标识共同确定。Server 持有来源、确认和结果视图。Node 持有本地执行记录和出站事件。原生路径还记录实际线程和轮次。跨端同一 `task_id` 是业务关联，数据库不互设外键。制品元数据定位各自磁盘上的已验证字节。

```mermaid
erDiagram
  SERVER_AGENT ||--o{ SERVER_TASK : "登记目标"
  SERVER_TASK ||--o{ SERVER_ARTIFACT : "任务内元数据"
  SERVER_ARTIFACT ||--o| SERVER_DISK_FILE : "已发布 storage_key"
  SERVER_TASK ||..o| LOCAL_EXECUTION : "协议 task_id"
  LOCAL_EXECUTION ||--o| NATIVE_FACT : "本地原生执行事实"
  LOCAL_EXECUTION ||..o{ LOCAL_DISK_FILE : "本地输入或待上传文件"
```

图中 `SERVER_AGENT`、`SERVER_TASK` 和 `SERVER_ARTIFACT` 是 Server SQLite 的 `agent`、`task` 和 `artifact`。`LOCAL_EXECUTION` 和 `NATIVE_FACT` 是本地 SQLite 的 `LocalExecution` 和 `NativeFact`。本地单例 `NativeBinding` 记录绑定，Server 的 `feishu_nonce` 记录防重放数据。两者均不按任务关联。两个 `DISK_FILE` 实体表示磁盘文件。字段、索引和迁移见[存储](storage.md)。

## 主链路在持久提交后确认

```mermaid
sequenceDiagram
  participant U as 合成来源
  participant S as Go Server
  participant D as Node daemon
  participant A as fake
  U->>S: 提交已登记授权的 dispatch
  opt 需要确认
    S-->>U: 持久保存待确认绑定和期限
    U->>S: 提交匹配的 confirmation
  end
  D->>S: GET /v1/poll
  S-->>D: 返回有资格的派发
  Note over D: 保存整批及 accepted，验证输入，提交启动记录
  D->>A: 执行合成任务
  A-->>D: 返回匹配的运行或终态证据
  Note over D: 持久保存事实及有序出站事件
  D->>S: POST /v1/events
  S-->>D: 提交后返回 last_event_seq
  Note over S: 首次结果写入模拟回复记录
  U->>S: 读取结果和模拟回执
```

有输出制品时，执行端先提交清单，再上传并等待发布；结果只引用可读制品。每条事件独立回报，状态和结果均按同一任务连续编号。[协议](protocol.md)解释各回执，[恢复](recovery.md)解释各失败点。

## 重开恢复传输和证据

```mermaid
sequenceDiagram
  participant D as Node daemon
  participant S as Go Server
  Note over D: 启动记录或出站事件已持久保存
  D->>S: 报送事件
  Note over S: 可能已提交，回应可能丢失
  Note over D: 重开原有本地 SQLite 和制品根
  D->>S: sync 对账
  S-->>D: 返回已提交的连续水位
  D->>S: 原样补报水位后的事件
  opt 启动记录存在且执行证据不足
    Note over D: 原生登记兼容时重开先标记 unknown<br/>仅在当前可信连接重新取得精确查询授权后才查原轮次
  end
```

图中的 sync 补报不授予原生查询权限。原生宿主须匹配持久登记。单次冒烟宿主每次打开生成新 endpoint，重启不能直接查询旧轮次。见[重开与关闭](recovery.md#重开时从最后一次已提交的事实判断)。

先保存启动记录会在外部启动结果不明时留下未决任务。这一代价用于阻止重复副作用。连续水位给两端一个可核对的交接点。单个 Server 管自己的 SQLite，执行端断线时仍保留本地证据。扩展多 Server 写入、证据丢失恢复和存储容量需要独立设计与测量。取舍见[决策约束](decisions.md)。

## 身份、数据和诊断各有边界

| 规则 | 现行约束 | 未落地或未验证 |
| --- | --- | --- |
| 接纳授权后才派发 | Server 先验证凭据作用域和执行端、Agent 的登记组合。fixture Bearer 只进合成入口，执行端 Bearer 只进执行接口。待确认任务绑定原来源、目标、内容和期限，匹配并提交后才取得派发资格。 | 生产飞书入口与卡片回调未接通。v0.12 两机 WSS、HTTPS 及相应认证尚未落地验证。 |
| 执行和成果披露分别授权 | 任务创建使用预登记的模拟 `reply_ref`，结果提交只记录模拟发送结果。见[任务创建](../../server/task.go#L156-L159)和[结果记录](../../server/events.go#L60-L76)。 | 历史取舍见 Connie 技术设计 v0.11 §4.3 和 v0.12 §5.2 至 §5.4。允许 Agent 执行任务，不授予向原请求者或第三方披露成果或本地文件的权限。历史个人版默认先将结果交给所有者，再由所有者决定是否分享。团队共享 Server 的受众和分享策略尚未实现。 |
| 观察权限不通用 | 自定义可信宿主可注入独立观察策略。观察接口使用独立 cookie，并按生产来源投影数据。业务和合成路由拒绝携带观察 cookie 的请求。 | 当前可执行文件未注入观察策略。观察生产来源尚未接通。 |
| 两端各管本地数据 | 两个信任域有独立 SQLite 与制品目录。`task_id` 是业务关联。文件路径和数据库均不跨端共享。制品经受限接口传递，清单和字节按任务归属校验。Server 验证长度、SHA-256 和配额后发布，`storage_key` 定位 Server 文件。`local_ref` 只作执行端引用。Go 限制根内读取及普通文件，Node 额外显式拒绝符号链接根和文件。 | 原生制品按设计保持 `not_connected`。真实 app-server 协议及两机数据隔离未运行验证。 |
| 日志只为诊断关联 | 选择固定事件、原因与允许字段。禁止记录凭据、原始错误、请求正文、文件字节和本地路径。两端使用原 UTF-8 标识摘要关联状态和 ACK。Node 有有界缓冲、丢弃计数和故障停用，持久记录独立于日志。 | Go 未实现日志写失败计数、背压或退出排空。Node 异步管道故障、轮转和生产负载仍待验证。 |

详细规则见[日志](logging.md)、[存储](storage.md)、[协议](protocol.md)、[恢复](recovery.md)和[观察服务](../../server/OBSERVER.md)。代码评审按[仓库开发指南](../../AGENTS.md)核对敏感字段、授权和证据。

## 按实际改动进入对应设计

1. 接入执行 Agent 时，从 [产品设计](../PRODUCT_DESIGN.md)确认职责。从 [协议](protocol.md)检查执行端登记、目标模式、消息和适配器证据，从 [存储](storage.md)确认记录所有权。新真实适配器需验证隔离、原生标识和可查询证据，当前 CLI 无真实适配器开关。实现时先用合成配置登记执行端和 Agent，匹配目标、范围和输入，再核对有据的运行、终态和制品回报。接入真实适配器需另外确定受信能力证据、排他和断线核对方式。
2. 改恢复时，先读[恢复](recovery.md)的提交边界和禁止重启规则，再查[存储](storage.md)的事务与[协议](protocol.md)的水位。既有断言见 [server_test.go](../../server/server_test.go) 与 [local.test.mjs](../../local/local.test.mjs)。
3. 查技术约束时读 [F1 模拟传输](transport.md)、[F1 契约备注](contract-notes.md)和[设计来源沿革](source-map.md)。观察相关改动读[产品设计](../PRODUCT_DESIGN.md)及[观察服务](../../server/OBSERVER.md)。评审使用[仓库开发指南](../../AGENTS.md)。

生产飞书、观察策略接入、两机传输、真实 app-server 协议和原生制品均有独立边界。原生制品按设计保持 `not_connected`。受控冒烟设计为启动一次真实 Codex 模型轮次，现有记录未在获准宿主机执行。架构或证据变化时更新本页及相关专题。

## 受管本机部署

受管 CLI 从统一包启动同一 Go Server 和协作 Daemon，分别使用独立 SQLite 文件。鉴权健康挑战负责实例归属检查，已有用户控制 IPC 负责 Daemon 就绪验证。外部 Agent 的宿主桥继续按独立能力检测。见[本机冷启动和发布](cold-start.md)。

阶段 2A 的协作宿主由本地 Daemon 注入。分页工作先持久接收，宿主回执、结果摘要及停止证据各有独立提交路径。Server 重启后的运行资格依赖仍在跑的宿主证据。宿主与协调器的回调边界见 [Router 本地协作设计](router-local-collab.md#阶段-2b-宿主接入点)。

真实协作宿主由 `connie up` 装配。Router 在隔离配置和受管工作目录中启动。Worker 的 Codex 进程由私有终端桥控制，模型通过窄职责工具调用协作 API。Worker 工作区访问经桥检查授权，进程和线程使用经核对的批准目录。角色凭据在调用时从 Daemon 获取并保存在 CLI 调用上下文。显式 mock 使用单独的状态目录。

真实宿主把 Worker 原生停止证据与待补报摘要写入本地 SQLite，协调器负责恢复报告所需的任务凭据。回环工作台写入要求同源 Origin 与 JSON，并拒绝跨站 Fetch Metadata 和观察 cookie。

Stage A 的 Go CLI 为本机管理和协作显式选择过渡 Node 运行时。过渡短命令不从环境加载会话 provider，受控会话仍受 Daemon 认证 IPC 和 proof 约束。详见[本机冷启动和发布](cold-start.md)。

## 已有会话的自主协作

已有会话经本机私有 Unix socket 请求 Daemon 登记，随后使用限定于成员或任务的 Worker 凭据访问 Server。Server 区分 `controlled` 与 `cooperative`，并用成员代次限制两种模式下的成员和任务凭据。前者的受控宿主链路核验 proof、占用、排他、lease 和原生停止证据。后者使用逻辑会话 ID、自主收件箱、任务认领和自报结果。Server 从受控 Daemon 工作页排除自主任务和认领，工作台按证据来源投影。见[自主协作协议](protocol.md#已有会话自主协作)。

## Stage B Go 协作候选

`connie up` 默认启动独立 Go Server 和 Go Daemon 进程。短生命周期 CLI 通过私有 Unix Socket 请求本地认证操作，通过角色凭据调用协作 HTTP API。真实宿主经 Go stdio RPC 或显式选用的 Codex exec 进入独立配置。见 [Stage B 运行说明](go-stage-b.md)。
