# 系统架构与核心业务流程

本文基于当前源码实现呈现 Connie 的分组件架构图与跨组件核心业务流程图。各组件内部状态机、接口契约与本机运行细节分别见 [server.md](server.md)、[cli.md](cli.md)、[daemon.md](daemon.md)、[storage.md](storage.md) 与 [decisions.md](decisions.md)。

## 分组件架构图

Connie 编译为单个零 CGO 的 Go 可执行文件 `connie`，包含协调服务端（Server）、本机守护进程（Daemon）和命令行（CLI），内嵌工作台和观察页静态资源。Server 管理项目配置和可选的 IM 适配器。Server 与 Daemon 通过 HTTP 接口和 WebSocket 长连接通信，分别维护 SQLite 数据库。CLI 使用本机私有 Unix Socket 控制通道访问 Daemon。

```mermaid
flowchart TB
  subgraph Browser["浏览器同源界面 (web/)"]
    WB["工作台 UI (/workbench/)"]
    OBS["只读观察页 (/observe/)"]
  end

  subgraph External["模拟与嵌入边界"]
    FIX["模拟请求方与外部执行端 (config.mock=true)"]
    FSH["飞书回调校验库接口 (Server.VerifyFeishu，未挂路由)"]
  end

  subgraph ServerProc["协调服务端进程 (connie server)"]
    API["http.Server 与顶层 chi 路由"]
    MH["受管停机与宿主模式"]
    WH["静态资源白名单"]
    HANDLER["协作、观察 API 与健康检查"]
    SDB[("Server SQLite (server.db)")]
    SATTACH[("聊天附件目录 (--message-attachments/attachment-*)")]
    SART[("F1 制品目录 (artifacts/blob-*)")]
    DOMAIN["业务层 (service)"]
    DATA["数据访问层 (dal)"]
    MOCK["Mock 路由 (handler/mock，仅 config.mock=true)"]
    IM["项目 IM 渠道适配器"]
    IMDB[("适配器收发状态")]
    IM --> DOMAIN
    IM --> IMDB
    API --> MH
    API --> WH
    API --> HANDLER --> DOMAIN --> DATA --> SDB
    API --> MOCK --> DOMAIN
    DATA --> SART
    DATA --> SATTACH
    FSH -. "幂等消费 feishu_nonce" .-> SDB
  end

  subgraph LocalHost["本机执行与控制域 ($CONNIE_HOME)"]
    CLI["CLI 与受管生命周期 (connie up / stop / status / collab ...)"]
    SESS[("私有配置与会话绑定 (config/, run/, sessions/, user.json)")]
    DMN["Daemon 守护进程 (connie daemon run)"]
    DDB[("本机 SQLite WAL (daemon.db)")]
    HR["宿主运行时 (host.Runtime)"]
    ROUTER["Router 受管会话 (router-home / router-work)"]
    WORKER["Worker 受管会话 (worker-home / workspace)"]
    COOP["外部已有会话 (通过 CLI 自主协作)"]

    CLI --> SESS
    COOP --> CLI
    CLI -- "Unix Socket (/control, Bearer user)" --> DMN
    CLI -. "启停门禁与进程身份核验" .-> DMN
    CLI -. "启停门禁与 HMAC 挑战" .-> API
    DMN --> DDB
    DMN --> HR
    HR -- "Router 宿主适配器" --> ROUTER
    HR -- "Worker 宿主适配器" --> WORKER
  end

  WB -- "HTTP (/v1/collab/workbench/*, /workbench/host.json)" --> API
  OBS -. "HTTPS + 独立 Cookie (/observe/v1/*，需宿主注入策略)" .-> API
  FIX -. "HTTP (/fixture/*, /v1/poll, /v1/events, /v1/artifacts/*)" .-> API
  DMN -- "HTTP 轮询工作、认领、事件回执与凭据签发 (/v1/collab/*)" --> API
  DMN -- "WebSocket 保活 (/v1/collab/daemons/{daemon_id}/connect)" --> API
  CLI -- "HTTP 角色与用户请求 (/v1/collab/*)" --> API
  IM -- "项目绑定、用户消息与回复日志" --> API
  IM -- "渠道事件与消息 API" --> IMPLATFORM["IM 平台"]
```

- **服务端职责与协议边界**：见 [server.md](server.md) 与 [观察说明](../../internal/server/handler/OBSERVER.md)。
- **CLI 命令入口、参数与角色分流**：见 [cli.md](cli.md)。
- **本机生命周期、Daemon 守护进程与宿主适配**：见 [daemon.md](daemon.md)。
- **两端数据库与文件归属**：见 [storage.md](storage.md)。

## 业务核心流程图

### 收件箱与会话提醒

Router 和 Worker 共用 Server 收件箱的入箱、分页、详情和已读确认逻辑。发送方按角色或成员 ID 寻址。Server 先持久化正文，Daemon 再通过宿主适配器向目标会话发送包含协同空间头和正文摘录的提醒。会话来源和适配器能力只影响提醒与执行方式。

```mermaid
sequenceDiagram
  participant A as 发送方
  participant S as Server
  participant D as Daemon
  participant B as 收件方会话

  A->>S: 发送消息或创建协作事项
  S->>S: 写入收件方的协作事件并生成 work_id
  S-->>A: 已入箱
  D->>S: 获取待提醒事项或受管任务
  D-->>B: 协同空间头 + 正文摘录 + read/ack 指令<br/>指派类另加授权与直接执行说明
  B->>S: inbox read 读取目标条目
  B->>S: inbox ack 确认已读
```

#### 存储与权限

- `collab_event` 保存正文和收件人。Router 收件箱按 `space_id` 绑定当前 Router 角色，包含 Worker 来信、存量提问、用户消息、用户对决策的回复、受控 Worker 就绪通知及任务结果通知。Router 换绑后可凭当前项目授权读取已有条目。
- Worker 收件箱按 `space_id`、`inbox_worker_id` 和 `membership_epoch` 绑定，包含定向消息、问题回复、任务、引导和取消。缺少收件人或成员代次的历史记录保留在事件表中。受管任务凭据限于当前任务绑定的条目。
- 受管 Router 运行 `connie inbox --space SPACE --json` 时，Daemon 确认活跃会话归属，并以可续签的 Router 凭据读取项目收件箱。`connie inbox --session SESSION --json` 以成员凭据读取 Worker 收件箱。两者均支持 `--after` 分页、`--item WORK_ID` 查看详情和 `--ack WORK_ID` 确认已读。超出列表预算的条目可单独读取。每次确认都校验权限，并按条目去重。
- Router 和 Worker 通过 `connie send` 互相发信。`--reply-to WORK_ID` 将上文标识保存为 `item_id`，同一条目可多次跟进。Router 使用 `--target WORKER_ID` 指定收信人，Worker 发往 `router`。Worker 来信进入 Router 收件箱和项目日志。存量提问可通过旧 `connie reply` 作答，仍保留一次绑定。项目所有者可在工作台的 Worker 会话中查看定向消息正文，并通过 `POST /v1/collab/workbench/spaces/:space/workers/:worker/messages` 向仍挂载的成员发送普通消息。工作台沿用同源及项目所有者校验。任务状态待核验、项目显示 `unknown` 时，Router 和项目所有者仍可给该项目中已挂载的 Worker 写入普通消息，任务派发仍需等待对账。请求按调用者、项目、目标 Worker 和 `request_id` 去重，发送者由服务端填写。

- 用户直发与 `worker_message_notice` 在同一事务写入。后者进入 Router 收件箱，带目标 Worker、发送者标识、原消息 `work_id` 和正文，以 `router_only` 排除于用户日志。Daemon 提醒 Router 阅读知会，且不会为该条目设置 PMO 自动回复绑定。
- 工作台从项目 `/log` 和任务投影按 Worker、消息引用、存量提问、任务和投递标识关联事件。Router 会话保留项目提问与结果，并为定向消息提供跳转摘要。Worker 会话仅显示 Connie 协作内容。
- 工作台引用回复沿用当前会话的发送接口。客户端提交原事件游标 `reply_to_cursor`，Server 从同项目、当前会话可引用的公开事件提取至多 240 个字符的摘录。引用以 `reply_to` 与正文一起写入收件箱和日志，供接收方读取上下文。Worker 消息的分段读取在首段包含引用。

#### 提醒与执行

托管 Router、托管 Worker、受控启动和合作 Worker 页均使用面向 Agent 的英文协作提醒。Router 有图和无图消息使用同一套提醒文案。共用的英文协同空间头标明 Connie 协同空间及其空间 ID，并简要说明协同空间是用户、Connie Router 和 Worker 协调消息、任务指派与结果的共享工作区。

仅指派条目（`message`、`reply` 和已接受的 `task`）会额外说明任务由 Router 派发且已获用户授权，Agent 应直接执行明确指派的工作，不得询问用户是否继续。会话仍按协议读取条目并 ack，ack 表示已读。

受控启动的 `worker_ready` 提醒包含协同空间头和就绪元数据，取得原请求时一并内联。Router 核验 Worker 和已有任务后，派发原请求中仍待处理的指派。

- `worker_message_notice` 可带协同空间头和正文，仅供知悉，不转发、不回复，也不含授权与直接执行说明。
- `question` 带协同空间头，可包含提问正文。Router 用 `connie send --target WORKER_ID --reply-to WORK_ID` 回答 Worker 提问；存量 `connie reply` 仍可兼容作答。`result_available` 带协同空间头，条目载荷包含 `task_id` 和 `delivery_state`。提醒引导 Router 在空间日志中查看任务和结果。两类提醒均不含授权与直接执行说明。
- 命令审批提醒沿用审批流程，不含授权与直接执行说明。协作技能要求在合并、部署、删除、操作指派范围外的仓库或采取其他超出指派范围的行动前先询问用户。工具和沙箱审批仍按原流程执行。

| 会话 | 提醒与读取 |
| --- | --- |
| 托管 Router | 支持会话内调用 Connie CLI 的宿主收到含协同空间头、正文摘录和条目 ID 的提醒，指派类提醒含授权与直接执行说明。Router 通过 `connie inbox` 读取并 ack。由用户消息触发的回合保留 PMO 自动回复绑定。 |
| 托管 Worker | 宿主提醒或任务回合开头包含协同空间头、正文摘录和条目 ID，指派类提醒含授权与直接执行说明。Worker 通过 `inbox` 工具读取并 ack，旧线程可通过 `context` 工具读取当前提醒关联的条目。运行中的引导和取消沿用宿主的引导与中断能力。 |
| 已接入的已有会话 | 支持原生队列的适配器按页合并提醒，内联协同空间头和各条目正文摘录。授权与直接执行说明紧跟各指派条目。`cancel` 保留正文和页尾共用的 read/ack 指引。混合页的页尾不包含授权与直接执行说明。Daemon 按成员保存投递游标。会话通过 `connie inbox` 读取并 ack，主动提醒取决于适配器能力。 |

受管任务由 Daemon 预留、认领和核验轮次，自主任务由 Worker 认领后执行。宿主工具可分段读取超长正文。

#### 状态和恢复

- **已入箱**由 Server 的事务提交确认。会话忙、宿主暂不可达或提醒结果未确认时，条目仍可读取。
- **已提醒**由宿主接受输入或原生队列接受提醒确认。Daemon 按宿主投递回执或本机游标记录进度。可确认未入队的提醒可重试，结果不明确时保留收件箱并避免重复插入提醒。
- **已读**由收件方发送 ACK 确认，与提醒回执、任务状态及回复写回各自记录。Worker 会话中的用户直发消息会显示简短状态，已有已读确认优先于投递回执。

### 受管实例冷启动与健康接管流程

`connie up` 在独占文件锁内准备 `$CONNIE_HOME` 目录与初始身份，通过标准输入单字节门禁顺序拉起或复用 `server` 与 `daemon` 子进程，并分别通过 HMAC 健康挑战与私有 Unix Socket 校验就绪状态。CLI 命令入口与参数见 [cli.md](cli.md)，本机生命周期细节见 [daemon.md](daemon.md#受管生命周期安装与诊断)，服务端受管入口见 [server.md](server.md#模块边界与启动装配)。

```mermaid
sequenceDiagram
  participant U as 用户 / CLI (cli/home)
  participant FS as $CONNIE_HOME (锁与清单)
  participant S as Server 子进程
  participant D as Daemon 子进程

  U->>FS: 获取 run/lifecycle.lock，初始化目录、identity.json、server.json 与 SKILL.md
  U->>S: 启动 connie server（阻塞等待 stdin 门禁）
  U->>FS: 采集进程身份，写入 run/instance.json
  U->>S: 写入门禁字节 0x01 放行初始化
  loop 轮询就绪（最长 25s）
    U->>S: GET /healthz（携带 X-Connie-Challenge）
    S-->>U: 200 OK + X-Connie-Instance HMAC 证明
  end
  U->>D: 启动 connie daemon run --managed（阻塞等待 stdin 门禁）
  U->>FS: 更新 run/instance.json
  U->>D: 写入门禁字节 0x01 放行初始化
  D->>S: POST /v1/collab/daemons/{id}/capabilities 紧接首轮扫描对账
  D->>S: 后台 GET /v1/collab/daemons/{daemon_id}/connect（建立 WebSocket）
  loop 轮询就绪（最长 25s）
    U->>D: Unix Socket POST /control {"op":"status"}
    D-->>U: ready=true 及宿主探测结果
  end
```

### 空间创建、唤醒与 Router 启动流程

工作台用户可提交 `request_id` 和 `name` 到 `POST /v1/collab/workbench/spaces`。持有用户凭据的调用方也可使用 `POST /v1/collab/spaces`。Server 以用户为项目所有者，按该所有者的唯一有效 Daemon 绑定填入 `daemon_id` 和 `scope`，创建 `ready` 空间并返回 `user_space`。成员随后可通过 `connie attach` 加入空间，自主协作登记会在满足条件时补发 `wake`。

项目所有者也可通过工作台为 Router 和 Worker 改名，或删除 Worker。删除事务记录发给 Router 的后台通知，提交后立即向用户返回结果，详见[协调服务端设计](server.md)。

初始成员（受控或自主模式）创建协同空间并挂载后产生 `wake` 工作项；Daemon 扫描并认领 `wake`，签发绑定该认领的 `router` 短时凭据，拉起隔离的 Router 会话并投递首轮协调指令。服务端空间与唤醒规则见 [server.md](server.md#空间成员与唤醒状态机)，Daemon 唤醒处理见 [daemon.md](daemon.md#工作处理与消息投递)。

```mermaid
sequenceDiagram
  participant C as CLI (collab start)
  participant D as Daemon
  participant S as Server
  participant H as Host Runtime (Router)

  C->>D: Unix Socket 请求 start_controlled 或 start_cooperative
  D->>S: POST /v1/collab/tokens（申请空间创建凭据）
  S-->>D: 短时 worker 创建凭据
  D->>S: POST /v1/collab/spaces（创建空间，状态 awaiting_attach）
  S-->>D: space_id
  D->>S: 挂载初始成员（受控 attachments 或自主 cooperative-registrations）并触发 wake
  S-->>D: 空间进入 ready，写入 notice:wake 事件

  D->>S: GET /v1/collab/daemons/{id}/work
  S-->>D: 返回待认领 wake 工作项
  D->>S: POST /v1/collab/claims（认领 wake）
  S-->>D: claim(state=claimed)，空间进入 running
  D->>S: POST /v1/collab/tokens（role=router, claim_id）
  S-->>D: router 短时凭据
  D->>H: StartRouter（在隔离目录下启动会话）
  H-->>D: 已验证原生线程证据
  D->>S: POST /v1/collab/claims/{claim_id}/events（kind=started）
  D->>H: Input（投递首轮空间目标协调提示）
```

### PMO 最终回复写回流程

支持会话内调用 Connie CLI 和采集回复的宿主，会将用户消息触发的 Router 回合的最终回复自动写回 PMO。宿主在回合成功结束后交接文本，Daemon 在后续 `Cycle` 中调用 `flushRouterReplies` 异步写回。Router 可通过 `connie send --target WORKER_ID --reply-to WORK_ID` 主动回复 Worker；存量 `connie reply` 仍可兼容。宿主能力详见 [Daemon 工作处理与消息投递](daemon.md#工作处理与消息投递)。

```mermaid
sequenceDiagram
  participant W as 工作台（PMO 对话）
  participant S as 协调服务端
  participant D as 本机 Daemon
  participant H as Router 宿主
  participant L as 本机存储

  W->>S: 用户发送消息，POST /v1/collab/workbench/spaces/{space}/messages
  opt 消息带配图
    S->>S: 将原图写入独立的聊天附件目录 (--message-attachments)
  end
  S->>S: 同事务写入消息事件、配图元数据和文件引用、投递及幂等记录
  D->>S: GET /v1/collab/daemons/{id}/work
  S-->>D: 返回工作项
  alt deliver 收到非通知的 Router 用户消息，message_id 与 work_id 一致
    D->>D: deliver 设置 Spec.ReplyMessageID 为 message_id
    opt 工作项带图片元数据
      D->>S: GET /v1/collab/spaces/{space}/messages/{message}/images/{image}
      S-->>D: 返回图片字节
    end
    D->>H: Input 启动回合，提供收件箱提醒或图文输入
    H->>S: 读取收件箱条目并确认已读
    H->>H: 采集最终助手回复
    opt 用户消息对应的回合结束
      H->>L: complete 交接至 localstore.Host["router-reply:"+message_id]，状态 pending
      Note over H,L: complete 持有宿主锁，仅做本机交接
      opt 本机交接失败
        D->>H: 后续 Cycle 开始时调用 RetryRouterReplies
        H->>L: 重试本机交接
      end
      D->>L: Cycle 调用 flushRouterReplies，读取就绪的 pending 回复
      opt Router 仍有效且 claim 匹配
        D->>S: GET /v1/collab/spaces/{space}/log，尽力查重
        alt 日志已有对应 item_id 的 reply
          D->>L: 标记 skipped
        else 未发现回复或查重失败（含响应超过 4 MiB）
          D->>S: POST /v1/collab/spaces/{space}/messages/{item}/replies（同一确定 RequestID）
          alt 服务端预检发现 router-reply:{item} 已有 seq=1
            S-->>D: 409 event_conflict
            D->>L: 标记 skipped
          else 写入成功
            S-->>D: 返回 reply 或回合终态
            D->>L: 标记 sent
          end
        end
      end
    end
  else wake、question、result_available、reply、通知或受控 Worker 输入
    Note over D,H: Worker 提问由 Router 读取并主动回复
  end
  W->>S: 轮询 GET /v1/collab/workbench/spaces/{space}/log?after={cursor}
  S-->>W: 返回日志增量，PMO 对话呈现已写入的 reply

  Note over S,H: Worker 会话来信由 Router 阅读并确认<br/>需要跟进时使用 connie send --target WORKER_ID --reply-to WORK_ID
```

### IM 流程

项目所有者在「设置 → 关联 IM」选择渠道、机器人和会话，并授权可触发 Router 的成员。每个项目保存一个绑定，Server 按 `provider` 注册适配器，统一管理绑定、访问范围、日志和启停。工作台从 Server 读取可选渠道、当前用户可见的机器人和渠道能力，再展示对应设置。适配器负责凭据、渠道专有标识校验、事件解析和发信，接入新渠道时在 Server 注册其适配器即可共用项目配置与 Router 链路。

适配器确认消息来自已绑定会话和授权成员后，保留渠道标识、消息及发送人 ID，以及可取得的会话、话题、提及和引用上下文。Server 核对当前绑定版本，以项目所有者身份复用用户消息操作提交正文 `text` 和通用来源 `origin`。Daemon 提醒 Router 读取收件箱，条目详情包含正文、来源和引用。真实 `app-server` Router 的最终答复写回 Space，工作台显示答复，适配器按原消息或话题回帖。回合失败、取消或无正文结束时，`router_reply_closed` 结束工作台等待，并让支持表情的适配器清理回执。

**飞书部署**

1. 在飞书开放平台准备企业自建应用并启用机器人，申请接收群聊 `@`、回复消息和读取引用的权限。需要表情回执或自动补齐名称时，再开通相应权限。
2. 将机器人注册到权限为 `0600` 的 `$CONNIE_HOME/config/feishu-bots.json`。`bot_open_id` 可通过机器人信息接口取得，`tenant_key` 可从企业信息接口或事件头取得。`owner_id` 默认为 `local-user`，也可指定 Connie 用户。独立 Server 使用 `--im-config-dir PATH` 指定私有配置目录。 [机器人接口](https://open.feishu.cn/document/client-docs/bot-v3/bot-overview) · [租户标识](https://open.feishu.cn/document/server-docs/api-call-guide/calling-process/get-access-token?lang=zh-CN)

   ```json
   [
     {
       "app_id": "cli_example",
       "tenant_key": "tenant_example",
       "bot_open_id": "ou_bot",
       "name": "Connie 测试机器人",
       "app_secret": "<App Secret>"
     }
   ]
   ```

3. 启动 Server 载入注册表，在目标项目的 IM 设置选择飞书并保存。填写飞书群 ID，授权成员每行填一个应用视角下的 `open_id`，可用 `ou_sender=林乔` 填写别名。同一机器人可以服务多个绑定群，共用一条长连接。选择「未关联」并保存即可关闭当前项目的接入。
4. 用 `connie logs --component server --follow` 查看 `provider=feishu` 的 `im.connected` 事件。首次连通后，在开放平台配置长连接订阅 `im.message.receive_v1` 并发布，将机器人加进目标群，再由授权成员 `@机器人` 验证收发。 [飞书长连接](https://open.feishu.cn/document/ukTMukTMukTM/uYDNxYjL2QTM24iN0EjN/event-subscription-configure-)

飞书适配器持久化入站、去重键、回复游标与发送进度，重启后继续处理。入站保存后贴 `GoGoGo`，飞书确认回帖后换成 `DONE`，表情调用失败时仍可投递正式答复。发送 50 分钟后仍无法确认的回复保留待核对状态，记录 `im.reply_unconfirmed`。结合消息和回复摘要可在 Server 日志里关联收发记录。 [日志说明](../../internal/pkg/slogx/LOGGING.md#im)

### 受控 Worker 审批启动（Spawn）流程

Router 申请新建受控 Worker 后，默认等待用户校验 `binding_hash` 并批准，开启空间自动批准后直接签发启动工作。Daemon 认领并消费一次性批准票据，在后台拉起无终端窗口的隔离会话并自动完成空间挂载。Server 在确认 `bound` 的同一事务写入 `worker_ready`，把启动申请、可派单的 Worker ID 和已有的原消息 ID 放入 Router 收件箱。审批契约与票据校验见 [server.md](server.md#受控-worker-审批与票据消费)，后台拉起细节见 [daemon.md](daemon.md#工作处理与消息投递)。

```mermaid
sequenceDiagram
  participant R as Router 会话
  participant D as Daemon
  participant S as Server
  participant W as 用户 (工作台 / CLI)
  participant H as Host Runtime (Worker)

  R->>D: 动态工具调用 spawn(role, cwd, tool, reason)
  D->>S: POST /v1/collab/spaces/{space_id}/spawns
  alt 空间已开启自动批准
    S-->>D: spawn_id (state=approved)，生成 spawn 工作通知
  else 每次确认
    S-->>D: spawn_id (state=pending)
    W->>S: GET /v1/collab/approvals（或 /v1/collab/workbench/approvals）
    S-->>W: 待审批项及 binding_hash
    W->>S: POST /v1/collab/approvals/{spawn_id}（decision=approve, binding_hash）
    S-->>W: state=approved，生成 spawn 工作通知
  end

  D->>S: GET /v1/collab/daemons/{id}/work
  S-->>D: 返回注入 approval_ticket 的 spawn 工作项
  D->>S: POST /v1/collab/claims（认领 spawn）
  S-->>D: claim(state=claimed)
  D->>S: POST /v1/collab/spawns/{spawn_id}/consume（提交 approval_ticket 与 binding_hash）
  S-->>D: grant_outcome=granted, launch_id, launch_state=claimed
  D->>H: Launch（在隔离目录下后台启动 Worker 会话）
  H-->>D: 原生线程证据（visible=false, intervenable=false）
  D->>S: POST /v1/collab/claims/{claim_id}/events（kind=started）
  D->>S: POST /v1/collab/tokens + POST /spaces/{space_id}/attachments（凭 attach_proof 挂载）
  S-->>D: worker_id (state=attached)
  D->>S: POST /v1/collab/claims/{claim_id}/events（kind=bound）
  S->>S: 同一事务写入 Router 收件箱的 worker_ready
  D->>S: 拉取新的提醒事项
  D-->>R: 提醒检查已就绪的 Worker
  R->>S: 从收件箱读取就绪条目和原请求
  opt 原请求仍待处理且任务尚未派发
    R->>S: 调用 dispatch，将任务写入 Worker 收件箱
  end
```

### 后台 Worker 命令审批流程

受管 Worker 的宿主在命令执行前向 Daemon 发起审批。逐次审批复用 Router 收件箱投递审批引用，Router 可拒绝或转交，审查超时后同一申请自动显示在项目工作台。用户选择始终批准后，Daemon 对该 Worker 会话的后续命令核验任务和成员绑定后直接放行。每次决定都由 Daemon 交回原来的 Worker 回合。详见 [Worker 命令审批](daemon.md#worker-命令审批)。

```mermaid
sequenceDiagram
  participant W as 受管 Worker
  participant D as Daemon
  participant R as Router 收件箱和会话
  participant U as 工作台用户
  W->>D: 请求在沙箱外执行一条命令
  D->>R: 投递审批引用并发起审查
  alt Router 拒绝
    R-->>D: 拒绝
    D-->>W: 拒绝命令
  else 转交用户或审查超时
    D-->>U: 显示 Worker 命令审批卡
    U->>D: 拒绝、批准本次或始终批准
    D-->>W: 返回原命令的审批结果
  end
```

### 受控任务派发、执行、取消与结算流程

Router 向受控 Worker 派发任务后，Daemon 先在本地独占预留会话并持久化 `claiming`，再向 Server 认领、签发任务凭据、持久化 `starting` 并启动原生轮次；运行中支持 `steer` 与 `cancel` 中断，轮次结束后分别对齐原生停止证据与任务报告摘要，确认服务端水位后释放会话预留。服务端任务状态机见 [server.md](server.md#认领事件与受控任务结算)，本机预留与结算见 [daemon.md](daemon.md#工作处理与消息投递)。

```mermaid
sequenceDiagram
  participant R as Router 会话
  participant S as Server
  participant D as Daemon
  participant H as Host Runtime (Worker)

  R->>S: POST /v1/collab/spaces/{space_id}/tasks（经 Daemon 工具转发）
  S-->>R: task_id (state=accepted, queued=true)
  D->>S: GET /v1/collab/daemons/{id}/work
  S-->>D: 返回 task 工作项
  Note over D,H: Reserve 独占预留 Worker 会话，落盘 CollabQueue(claiming)
  D->>S: POST /v1/collab/claims（session_id, input_busy=false, exclusive_turn=true）
  alt 认领前已被取消
    S-->>D: 409 task_cancel_pending（或撤销未启动任务）
    Note over D: 落盘 not_started 失败证据并释放预留
    D->>S: POST /v1/collab/claims/{claim_id}/events（kind=failed, not_started=true）
  else 认领成功
    S-->>D: claim(state=claimed)，任务绑定 claim_id 与 session_id
    D->>S: POST /v1/collab/tokens（申请绑定 task_id + claim_id 的 worker 凭据）
    Note over D: 落盘 CollabQueue(starting)
    D->>H: Start（调用 turn/start 启动原生轮次）
    H-->>D: turn_id
    D->>S: POST /v1/collab/claims/{claim_id}/events（kind=started, turn_id）
    opt 运行中引导或取消
      R->>S: POST .../steer 或 .../cancel
      D->>S: 拉取 steer 或 cancel 工作项
      D->>H: Steer(turn/steer) 或 Interrupt(turn/interrupt)
      D->>S: 提交 delivery_receipt 或 cancel_ack 事件
    end
    opt 模型调用 report 工具
      H->>H: 缓存本轮 summary
    end
    H->>D: turn/completed 原生通知，落盘 CollabHost 原生终态证据
    D->>S: POST /v1/collab/claims/{claim_id}/events（kind=stopped, state, turn_id）
    opt 存在待补报 summary
      D->>S: POST /v1/collab/spaces/{space_id}/tasks/{task_id}/reports（kind=result，省略 seq）
      S->>S: 校验原生轮次并分配下一个任务报告序号
    end
    S-->>D: 确认水位 last_seq，生成 result_available 通知 Router
    Note over D,H: 核对 LocalEvent 水位后 Release 释放 Worker 会话预留
  end
```

### 已有会话自主协作（Cooperative）流程

外部已有会话通过 CLI 经 Daemon Unix Socket 提交本地登记摘要加入空间；Router 派发的任务进入成员收件箱，CLI 在认领前由 Daemon 执行两阶段成员与目录核验，凭短时成员/任务凭据拉取收件箱、认领任务并自报进度与终态（`self_report`）。服务端自主协作接口见 [server.md](server.md#已有会话自主协作协议)，CLI 命令见 [CLI 如何操作本地存量会话](cli.md#cli-如何操作本地存量会话)，Daemon 侧流程见 [本地存量会话的接入与协作](daemon.md#本地存量会话的接入与协作)。

任务范围不授予宿主文件系统权限；实际执行仍受宿主沙箱和审批策略约束，超出可写范围的命令须按宿主策略申请授权。

新增自主成员时，Server 在登记事务内追加 `worker_joined` 后台通知。Daemon 将会话名、Agent 和成员标识投递给当前项目的 Router。通知和投递回执从用户会话流过滤，原成员重试接入或更新名称时沿用原登记。

```mermaid
sequenceDiagram
  participant A as 已有外部会话 (CLI)
  participant D as Daemon
  participant S as Server
  participant R as Router 会话

  A->>D: Unix Socket attach_cooperative（session_id=cs_*, cwd, registration）
  D->>S: POST /v1/collab/spaces/{space_id}/cooperative-registrations（提交 registration_hash）
  S-->>D: worker_id, membership_epoch
  D-->>A: 保存 LocalSession 与 sessions/.../binding.json

  R->>S: POST /v1/collab/spaces/{space_id}/tasks（派单给自主成员）
  S-->>R: task_id (state=accepted, delivery_state=waiting_for_claim)

  A->>D: Unix Socket member_credential（获取或续签成员凭据）
  D->>S: POST /v1/collab/tokens（attach_mode=cooperative）
  S-->>D: 绑定 server_epoch 与 membership_epoch 的成员凭据
  A->>S: GET /v1/collab/spaces/{space_id}/workers/{worker_id}/inbox
  S-->>A: 返回待认领 task 收件项

  A->>D: Unix Socket claim_cooperative（先保存本地 pending_claim）
  D->>S: POST .../tasks/{task_id}/cooperative-prepare（读取任务 scope 与成员 cwd）
  Note over D: 校验本地目录存在且与登记的目录一致；Server 核验任务范围属于空间范围
  D->>S: POST .../tasks/{task_id}/cooperative-prepare（提交 cwd，写入 60s 核验窗口）
  D->>S: POST /v1/collab/spaces/{space_id}/workers/{worker_id}/claims
  S-->>D: claim_id, state=running
  D-->>A: 清除 pending_claim，保存 task_id 与 claim_id

  A->>D: Unix Socket task_credential（获取任务专属凭据）
  A->>S: POST /v1/collab/spaces/{space_id}/tasks/{task_id}/reports（kind=progress | result, source=self_report）
  S-->>A: last_seq 水位确认，完成终态结算并通知 Router
```

### 跨端重启与状态对账恢复流程

Server 重启时在初始化事务内将受控在途空间、认领、任务与已认领启动置为 `unknown` 并生成新 `server_epoch`。Daemon 检测到新代次或自身重启后，从最后完整扫描水位重新拉取工作页与在途认领，按「先 Worker 任务、后 Router」顺序向宿主核对原生证据并经 Outbox 补报对账事件、刷新短时凭据。两端恢复规则分别见 [server.md](server.md#重启降级与状态对账) 与 [重启后恢复策略](daemon.md#重启后恢复策略)。

```mermaid
sequenceDiagram
  participant S as Server
  participant D as Daemon
  participant H as Host Runtime / CollabHost

  Note over S: 重启初始化：受控在途 space/claim/task/spawn 置为 unknown，生成新 server_epoch
  D->>S: GET /v1/collab/daemons/{id}/work?after={checkpoint}（逐页扫描至 scan_complete=true）
  S-->>D: 工作项、活动 claims 与新 server_epoch
  Note over D,H: 发现 server_epoch 变化时清空凭据缓存并使宿主旧 token 失效；落盘 SavePage

  loop 先对账 task/spawn 认领，再对账 wake(Router) 认领
    D->>H: Reconcile(claim_id, session_id, task_id)
    alt 宿主证实仍在运行 (state=running, verified=true)
      D->>S: Outbox 补报 claim event (kind=reconcile, state=running, server_epoch)
    else 宿主已持久化任务终态或证实 Router 停止
      D->>S: Outbox 补报 stopped / reconcile 终态及待补报 result
    else 缺少原生证据（如 Daemon 已重启）
      D->>S: Outbox 补报 claim event (kind=unknown)，禁止自动重跑已启动轮次
    end
  end

  D->>S: POST /v1/collab/tokens（为运行中会话重签当前 server_epoch 凭据）
  D->>H: Refresh（注入新角色凭据）
```

### F1 任务信封模拟派发、确认门禁与回报流程

当配置 `mock=true` 时，Server 同时开放任务信封模拟入口与执行端轮询接口，用于验证任务内容摘要、确认门禁、制品上传校验及连续序号水位状态机（本机 Go Daemon 不调用此组接口）。协议与校验细节见 [server.md](server.md#f1-任务信封与模拟入口面)。

```mermaid
sequenceDiagram
  participant I as 模拟来源 (/fixture/feishu)
  participant S as Server (config.mock=true)
  participant E as 外部执行端 (/v1/*)

  I->>S: POST /fixture/feishu（dispatch 信封，核验预登记 mock_sources 与 content_hash）
  alt confirmation_required=true
    S-->>I: 200 任务视图（confirmation.state=pending, binding_hash, expires_at）
    I->>S: POST /fixture/feishu（confirmation 信封，decision=approve）
    S-->>I: 200 任务视图（Eligible=true）
  else 免确认来源
    S-->>I: 200 任务视图（confirmation.state=none, Eligible=true）
  end

  E->>S: GET /v1/poll?executor_id={id}&agent_id={id}
  S-->>E: messages: [dispatch（及未终态 cancel_request）]
  E->>S: POST /v1/events（status: accepted -> running，连续 event_seq）
  S-->>E: 200 {"last_event_seq": seq}
  opt 输出制品发布
    E->>S: POST /v1/artifacts/manifest（登记 hash、size、type、local_ref）
    E->>S: PUT /v1/artifacts/{task_id}/{artifact_id}（暂存校验 SHA-256 与配额后发布）
  end
  E->>S: POST /v1/events（result: 校验已发布制品，记录模拟回执 sent/unknown）
  S-->>E: 200 {"last_event_seq": seq}
```
