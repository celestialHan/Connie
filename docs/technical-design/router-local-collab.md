# Router 在后台编排，Worker 在用户会话中执行

## 文档状态与三分法

本文解决本地会话发起协同的问题：后台 Router（编排代理）安排工作，前台 Worker（执行代理）在用户可见的会话中执行。收益是编排不污染日常会话列表，用户仍能介入执行；代价是 Daemon（本地守护进程）需要管理两类会话、排队和恢复。

- **已实现**。Server 协作接口、Daemon 协调与角色 CLI 已接入。原 `/v1/poll` 模拟链路保留。
- **合成验证。** Go 进程内测试覆盖角色隔离、认领、审批、续接和恢复，Go 黑盒测试覆盖受管进程生命周期。
- **L2 真实 Codex 未验证**。当前会话安全挂载、真实 Router 和原生回合行为仍待 L2。Claude Code 保留契约，观察页保持现有范围。

本文保留历史设计取舍和候选默认值。检查命令见[仓库开发指南](../../AGENTS.md)。

## 用户从本地会话发起并取回协作结果

用户希望在正在使用的终端或 IDE 会话中直接下指令，让多个执行会话协作。编排过程不应挤进用户日常 Codex 会话列表。执行任务必须可见，用户需要知道当前正在做什么，并能取消或介入。

已拍板的本地入口为 Connie CLI（命令行工具）加 Skill（会话内操作指引）。顺序固定为：创建协作会话 → 自动挂载当前会话为 Worker → 唤醒对应的后台 Router 接管编排。自动挂载承接用户本次发起指令，不代表可静默接管其他会话。接管失败必须显示失败阶段和可继续的位置，不能跳过挂载后声称发起成功。

## Router 与 Worker 双层架构

1. **后台隐身 Router。** Daemon 在后台新拉起独立 Codex 进程，使用独立 `CODEX_HOME`（Codex 家目录）和托管工作目录。每条协作流，即一条协作会话，对应一个 Router 会话，以 `session_id`（原生会话续接标识）续接。一台 Daemon 可同时有多条协作流和多个并发 Router 会话。它们不出现在用户日常本地 Codex 会话列表中。
2. **前台显性 Worker。** 用户自己在终端或 IDE 打开的 Codex / Claude Code 会话可显式 attach（挂载）到协作会话，由 Router 统一调度。用户全程可见、可随时介入。经用户明确批准后，Daemon 也可拉起新的显性本地 Worker 并自动挂载进当前协作空间；这类 Worker 同样对用户可见，不得做成第二个隐身进程。已有受信会话桥接口及 L1 替身，真实 Codex 挂载待 L2。
3. **本地直接发起。** 任意本地会话都可作为产品入口。已拍板命令为 `connie collab start --goal`：创建协作会话、自动挂载当前会话为 Worker，再唤醒后台 Router 接管编排。具体工具适配范围仍受残留边界约束。
4. **Daemon 统一协调。** 同时管理 Router 与已挂载 Worker，负责认领与派发、防冲突排队、短时任务凭证、WebSocket 实时连接唤醒及 HTTP 回退、能力声明和重启后孤儿回收。CLI 按角色划分，权限在 Server 与 Daemon 的 Token 作用域层强制执行，不只靠 Skill 提示。
5. **Server 契约保持统一。** 本文把本地托管 Router 称为方案 2。未来方案 3 可将 Router 放到独立托管运行时，提供全天候服务。两者共用 Server 接口与工具契约，只替换宿主；方案 3 不在本次实施范围。
6. **角色化 CLI 与 Token 硬隔离。** 人用/运维使用用户态凭证；本地 Worker / 发起方使用 `worker` 作用域短时 token；后台隐身 Router 使用仅由 Daemon 注入的 `router` 作用域短时 token。命令清单见下文。越权调用由 Server 或 Daemon 直接返回 403。
7. **Router 申请新建 Worker 必须经人类确认。** Router 可调用 `connie worker spawn --role --cwd --tool --reason` 申请把新 Worker 加入当前空间，但调用后绝不能直接拉起进程。Server 生成待确认请求并向用户 `ask user`；只有用户明确批准后，Server 才向 Daemon 下发带审批凭据的指令，由 Daemon 拉起该显性 Worker 并自动挂载。拒绝或超时须返回 Router，不得私自启动。

```mermaid
flowchart LR
  U["用户：本地终端或 IDE"] --> C["Connie CLI + Skill"]
  C --> S["Server：协作状态、Token 作用域校验、人工审批"]
  C --> D["Daemon：认领、派发、排队、注入正确 Token"]
  S -->|"实时唤醒；不可用时 HTTP 回退"| D
  D --> R["后台隐身 Router
router 短时 token，仅 Daemon 注入"]
  D --> W["前台显性 Worker
worker 短时 token"]
  U <-->|"可见、可介入"| W
  W -->|"start / attach / report / artifact / ask-router / context"| S
  R -->|"list / dispatch / steer / cancel / finish / worker spawn"| S
  S -->|"越权直接 403"| C
  R -->|"申请新建 Worker，不得直接启动"| S
  S -->|"ask user：角色、目录、工具、原因"| U
  U -->|"明确批准或拒绝/超时"| S
  S -->|"仅批准后下发审批凭据"| D
  D --> W2["新的显性本地 Worker 会话"]
  U <-->|"可见、可介入"| W2
  W -->|"匹配任务的执行证据"| D
  D -->|"状态与结果回写"| S
```

图中是 Server、Daemon 与受信会话宿主的职责关系。Router 提出计划和派单；Server 校验 Token 作用域与授权，并保存协作事实；Daemon 控制本地启动资格、会话排他，以及向正确进程注入短时凭证；Worker 执行获准任务。Skill 只是操作指引，不是权限边界。挂载不是对整个项目的无限授权。执行授权也不等于向第三方披露结果的授权。

Router 和 Worker 同机是推荐默认，尚待 Tony 决定。独立家目录解决会话隔离，不自动解决登录问题，也不授予项目访问权。新建 Worker 在用户批准前不得启动；批准后也必须是用户可感知的显性会话，不能因为由 Daemon 拉起就改成隐身进程。

与现行任务目标模式的关系：现行协议已有 `create_managed`（显式新建进程，派发不预填线程）和 `bind_existing`（指定已有原生线程并核对能否安全接入），见[任务目标模式](architecture.md#信封保留业务身份和执行目标)。本次基线沿用同一区分：隐身 Router 按新建托管进程理解；用户已打开的会话按 `bind_existing` 挂载为 Worker；用户批准后新建的 Worker 虽由 Daemon 拉起，但属于显性本地 Worker，随后按挂载关系调度。这只是语义对齐，不表示现行 HTTP 轮询或 fake 适配器已经实现协同编排，也不提前冻结字段映射。

## 从创建到结果回写的顺序

下图为基线交互。具体抢占优先级使用残留边界第 3 项的推荐默认，尚待拍板。

```mermaid
sequenceDiagram
  participant U as 用户与当前本地会话
  participant C as Connie CLI + Skill
  participant S as Server
  participant D as Daemon
  participant R as 后台隐身 Router
  participant W as 已挂载的显性 Worker
  U->>C: connie collab start --goal
  C->>S: 创建协作会话（可去重的请求）
  S-->>C: 返回协作标识与状态
  C->>D: 自动挂载当前会话为 Worker
  D->>S: 登记挂载关系与能力
  S-->>D: 确认挂载
  D-->>C: 挂载成功且对用户可见
  C->>S: 请求唤醒该协作流的 Router
  S-->>D: WebSocket 唤醒；不可用则 HTTP 拉取
  D->>S: 认领本次编排任务，领取短时凭证
  S-->>D: 返回有效认领与任务范围
  D->>R: 独立进程启动或按 session_id 续接
  R->>S: 通过统一工具契约提交 Worker 派单
  S-->>D: 提供经授权的任务
  D->>S: 认领任务并核对挂载与启动资格
  Note over D,W: 用户输入或用户回合占用时，派单等待（推荐默认）
  D->>W: 通道可用后开始一个 Router 派单回合
  opt 用户明确取消或介入（推荐默认）
    U->>D: 请求取消当前派单并介入
    D->>W: 请求中断，等待匹配的停止证据
    Note over D,W: 中断回执不等于终态，不立即并行启动新回合
  end
  W-->>D: 返回与任务及原生回合匹配的证据和结果
  D->>S: 持久保存后回报状态与结果
  S-->>D: 提交后确认；丢失时可原样补报
  R->>S: 读取已有结果并继续编排或汇总
  C->>S: 查询协作结果
  C-->>U: 返回结果及仍未决的事项
```

创建成功而挂载失败时保留协作标识，修复后继续同一次挂载，不重复创建协作流。发起命令为 `connie collab start --goal`，使用 `worker` 作用域短时 token。唤醒只是提醒检查工作，不授予启动资格。启动回执丢失时进入对账，不因再次唤醒重放有副作用的回合。向 Router 进程注入的是 `router` 作用域短时 token，不得把该凭证交给用户会话。

### Router 申请新建 Worker 必须先问用户

```mermaid
sequenceDiagram
  participant R as 后台隐身 Router
  participant S as Server
  participant U as 用户
  participant D as Daemon
  participant W2 as 新的显性 Worker
  R->>S: connie worker spawn --role --cwd --tool --reason
  Note over S: 校验 router token；只生成待确认请求，不启动进程
  S-->>R: 已受理，等待用户确认
  S->>U: ask user：角色、目标目录、工具类型、创建原因
  alt 用户明确批准
    U->>S: 批准该次创建请求
    S->>D: 下发带审批凭据的启动与自动挂载指令
    D->>S: 核验审批凭据后才拉起进程
    D->>W2: 启动用户可感知的本地 Worker 并自动挂载
    D->>S: 登记挂载关系，对用户可见
    S-->>R: 新 Worker 已加入当前协作空间
  else 拒绝或超时
    U->>S: 拒绝，或到达确认时限
    S-->>R: 未创建；不得转化为直接启动
  end
```

待确认请求由 Server 保存。同一请求的重复提交不得变成第二次启动。没有有效审批凭据时，Daemon 必须拒绝拉起进程。拒绝、超时或对账失败都要回给 Router，且不得在本机私自补启。

## 核心契约先固定语义，再冻结接口形状

角色约束已接入 CLI 与 `/v1/collab`。HTTP 路径与状态枚举见 [协作契约](../../contracts/collab-v1/index.schema.json)。现行 `/v1/poll` 保留。

### 按角色划分的 CLI 与 Token 硬隔离

权限校验必须在 Server 和 Daemon 的 Token 作用域层强制执行。Skill 或提示词只能指引该用哪条命令，不能作为放行依据。作用域不匹配、凭证缺失、过期或被用于未授权命令时，直接返回 403，不执行副作用。

| 作用域 | Token 来源 | 允许的命令 | 硬限制 |
| --- | --- | --- | --- |
| 人用 / 运维（用户态） | 用户登录后的用户态凭证 | `connie login`、`connie status`、`connie daemon start` / `stop` / `status`、`connie skill install` | 不得调用协作派单、收口、执行汇报、申请新建 Worker 或注入 `router` / `worker` 短时 token。越权直接 403。 |
| 本地 Worker / 发起方（`worker`） | 当前协作的 `worker` 作用域短时 token | `connie collab start --goal`、`connie attach`、`connie detach`、`connie report progress` / `result` / `blocked`、`connie artifact add`、`connie ask-router`、`connie context` | 禁止调用派单或收口，包括 `connie dispatch`、`connie steer`、`connie cancel`、`connie collab finish`、`connie worker spawn` 及其他 Router 命令。越权直接 403。 |
| 后台隐身 Router（`router`） | 仅由 Daemon 注入的 `router` 作用域短时 token | `connie workers list`、`connie collab log`、`connie artifacts list`、`connie dispatch`、`connie steer`、`connie cancel`、`connie decision request`、`connie collab finish`、`connie worker spawn --role --cwd --tool --reason` | 该 token 不得交给用户会话或写入日志。`worker spawn` 只产生待确认请求，绝不直接拉起进程。不得获取用户态登录凭证，也不得把自身凭证提升为长期 Daemon 凭证。越权直接 403。 |

Daemon 必须按进程角色注入对应短时 token：Router 进程只拿 `router` 凭证，已挂载或新建的 Worker 只拿 `worker` 凭证。发现错授、外泄或伪造作用域时拒绝执行并记录安全事件（不含凭证本身）。

### 申请新建 Worker 的人工确认

| 契约与主体 | 输入与输出 | 失败与重试含义 |
| --- | --- | --- |
| `connie worker spawn`：Router 发起，Server 生成待确认请求，用户批准后 Daemon 启动 | 输入 `--role`、`--cwd`、`--tool`、`--reason`，以及当前协作标识与 `router` token。Server 输出待确认请求，并向用户 `ask user`，写明角色、目标目录、工具类型和创建原因。用户明确批准后，Server 向 Daemon 下发带审批凭据的启动与自动挂载指令；输出为已加入空间的显性 Worker 及其可见状态。 | 调用成功只表示请求已受理，不表示进程已启动。拒绝或超时返回给 Router，不启动、不挂载。无审批凭据或凭据与请求不一致时，Daemon 必须拒绝启动。重复同一待确认请求不得拉起第二个进程。新建结果必须是用户可感知的本地 Worker 会话，不得做成隐身 Router 或隐身执行进程。 |

该门禁可与 `connie decision request` 共用向用户提问的展示通道，但新建 Worker 的审批语义不得弱化：缺少明确批准或审批凭据时，不能改成自动创建。确认渠道、等待时限和可见呈现方式见残留边界第 10、11 项。

| 契约与主体 | 输入与输出 | 失败与重试含义 |
| --- | --- | --- |
| 协作会话：CLI 创建，Server 持有 | 输入发起人、请求去重标识、目标与授权范围；输出稳定的协作标识和状态。状态需区分等待挂载、可编排、运行、等待介入、结束及未决，具体枚举待冻结。一条协作流关联一个 Router 会话，可有多个 Worker 和任务。 | 同一请求同内容返回同一协作会话，内容冲突拒绝。协作标识不使用 `session_id` 替代；本地续接指针丢失不删除 Server 业务状态，也不代表任务未执行。 |
| attach / detach（挂载 / 解除挂载）：用户经 CLI 发起，Daemon 核验，Server 登记 | 输入协作标识、当前会话身份、工具类型、可用能力与授权范围；输出挂载关系及可见状态。自动挂载仅用于发起流程的当前会话。用户可查看归属和派单并请求解除挂载。 | 无法证明会话身份、排他控制或安全接入能力时拒绝挂载。重复同一挂载返回原关系。解除挂载先停止新派单；在途回合保留证据并按取消规则处理，不把 detach 当成任务完成或关闭用户终端。 |
| 认领与派发：Router 提交，Server 验权，Daemon 认领执行 | 输入协作、任务、目标 Worker、指令摘要及授权；输出唯一有效认领、派发状态与任务范围。后台编排任务也先认领再启动 Router。Daemon 在启动前持久保存资格，并核对挂载仍有效、通道可用。 | 重复认领读回原状态；竞争者不能同时获得有效启动资格。认领与实际启动分别记录。超时或响应丢失须查原记录，不能靠换请求标识再次执行。 |
| 唤醒与能力位：Daemon 声明，Server 选择 | 能力位是对支持能力的明确声明，至少覆盖实时唤醒、HTTP 回退、会话挂载、续接及孤儿回收。优先 WebSocket 唤醒，再由 Daemon 拉取和认领；连接不可用时走已声明的 HTTP 回退。 | 唤醒可重复、可丢失，不消费任务。两种传输共用认领记录。缺少必需能力时返回明确不支持；允许的回退须可见，不把旧 Daemon 静默视为支持新能力。 |
| 短时任务凭证：Server 签发，Daemon 按角色注入 | 凭证必须带有明确作用域：`worker` 或 `router`，并限定当前协作、任务、Daemon 和允许命令。Router 只持有 `router` 凭证，Worker / 发起方只持有 `worker` 凭证。用户态登录凭证不用于这两类短时调用。返回有效期限，Server 与 Daemon 每次调用都校验作用域。 | 作用域或命令不匹配时直接 403，不执行副作用。不交付长期 Daemon 或用户登录凭据，不允许跨任务读写、权限提升、作用域改写或变成长效凭据。过期拒绝业务调用，不推断任务失败或重新执行。30 分钟、刷新与重新领取规则见残留边界第 4 项。凭证不写入日志或结果。 |
| 防冲突队列：Daemon 与 Worker 适配器 | 区分用户输入、Router 派单与取消/介入控制。挂载适配器必须报告输入占用及回合状态，Daemon 返回等待、运行或等待介入状态。一个回合不得混入两类提示，派单须保持可见。 | 无法检测占用或保证排他时阻止派单，不能直接向终端注入提示。超时不证明空闲。单通道、优先级与抢占具体规则见残留边界第 3 项；取消受理后仍等待停止证据。 |
| 孤儿回收：Daemon 重启后对账 | 核对持久认领、进程归属、Router 续接指针、Worker 挂载和 Server 任务状态；回收上一进程留下的托管资源与失效占用，保留在途证据。 | 只处理可证实归属 Connie 的托管资源，不回收用户自己的终端会话。进程退出不证明任务失败。结果不明保留未决，不自动重跑。Router 是否自动重启见残留边界第 5 项。 |
| Server Router 接口与工具契约：Router 经宿主访问 Server | 统一提供读取协作与授权、列出可派发 Worker、提交派单、读取任务证据、请求取消、提交编排进度/汇总，以及申请新建 Worker 的语义。输入输出围绕协作、任务、授权、去重身份、Token 作用域和证据，不依赖本地终端或磁盘路径。新建 Worker 仍须走人工确认，不因宿主不同而改成自动拉起。 | 方案 2 和未来方案 3 使用相同的授权、作用域校验、认领、幂等、错误与证据规则。宿主替换不能扩大权限或跳过 403，汇总不能代替 Worker 终态证据。协议能力不匹配时明确拒绝，不另做一套业务协议。 |

### 状态保存在 Server，本地会话只用于续接

Server 保存协作会话、挂载关系、任务、授权、认领与结果。Daemon 保存本地进程归属、协作到 Router `session_id` 的映射、Worker 原生会话绑定、队列占用和待回报证据。续接指针可以丢弃，但不能据此丢弃任务事实。删除指针或进程退出都不产生新的执行资格。

这是数据归属设计，未新增数据库表。现有两端存储及恢复规则见[存储](storage.md)和[恢复](recovery.md)。实施时再确定新增记录结构、唯一约束、事务边界和迁移方式；不得把现行任务表或本地绑定记录直接宣称为已支持协作。容量评估需要测量并发进程资源和队列积压；并发数建议见第 9 项，未测量前不承诺吞吐量。

### 权限不能因后台运行而放宽

不默认跳过权限审批，不使用 `--yolo`、`--dangerously-bypass-approvals-and-sandbox`、`--sandbox danger-full-access` 或同等自动放行。需要审批时，后台任务等待用户通过明确渠道处理；无法安全处理审批时停止推进，不能为了无人值守而扩大权限。Router 申请新建 Worker 尤其不得把「后台方便」当成免确认理由。

不默默复制用户默认 `CODEX_HOME` 中的登录凭据到托管家目录。模型登录授权、用户态 Connie 登录凭证，以及 `worker` / `router` 短时任务凭证是不同授权，不能互相替代或改写作用域。本文及后续仓库文档不收录内部源码、私人路径或研究目录位置。

## 需 Tony 拍板的残留边界

以下表格保留基线设计阶段的候选值。首期实现与验证以本文及[仓库开发指南](../../AGENTS.md)为准。

| 边界 | 为什么还不能定 | 推荐默认 | 未拍板前实施不得擅自选择的后果 |
| --- | --- | --- | --- |
| 1. Router 如何登录 | 独立家目录没有用户日常登录，授权入口与凭据生命周期未定。 | 用户显式为 Connie Router 做一次单独登录或授权。禁止默默复制默认家目录凭据。 | 不得继承私人登录或把授权缺失变成自动登录；依赖登录的实施先等待决定。 |
| 2. 没有已挂载 Worker 时如何继续 | 需要新执行者时的确认等待时限和可见呈现仍未定，但能否私自启动已拍板：不能。 | Router 不直接改用户项目，也不直接拉起进程。没有可用 Worker 时可规划、等待挂载，或调用 `connie worker spawn` 申请新建显性 Worker，并等待人类确认。执行只能派给已挂载的显性 Worker。 | 不得偷偷新拉隐身执行进程改仓库，不得把待确认写成已启动，也不得把编排授权当成项目写授权。确认渠道和可见呈现见第 10、11 项。 |
| 3. 输入与派单如何抢占 | 终端与 IDE 的输入占用和中断能力需核验，具体优先级未定。 | 同一 Worker 同时只跑一个回合，单通道排队。用户正在输入或用户回合运行时，派单等待；Router 回合中新的用户输入默认排队。明确取消或介入立即抢占并请求取消当前派单，取得停止证据后才交出执行通道。不中途混合提示。 | 不得悄悄覆盖用户输入、并行运行两个回合，或把立即请求中断写成已完成取消。无法保证排他时不派单。 |
| 4. 凭证期限与刷新 | 任务耗时、撤销与刷新策略尚未决定。 | 绑定协作、任务与当前 Daemon，默认有效期 30 分钟；未过期可刷新，过期必须重新领取并重新核验原任务资格。仅调用本任务范围接口，不能升级为长期 Daemon 凭证。 | 不得硬编码为已批准期限、无限刷新或绕过过期校验；重新领取凭证不产生重跑资格。 |
| 5. 重启后是否自动重启 Router | 旧进程与派单可能已产生副作用，续接安全条件仍需确定。 | 先对账；不明则未决/未知，不自动重新拉起 Router 或重放副作用派单。等下一次合法唤醒或用户明确继续后，再核验资格并按 `session_id` 续接。 | 不得把孤儿回收做成自动失败加自动重试。合法唤醒或明确继续也不豁免未知执行的对账要求。 |
| 6. Router 与 Worker 是否必须同机 | 远程挂载涉及新的身份、排他和故障边界。 | 本基线由发起用户本机 Daemon 同时托管该流 Router 和挂载 Worker；跨机器或 Server 侧全天候托管属于方案 3。 | 不得在首版暗中加入跨机器调度；只预留契约中的宿主替换，不据此建设方案 3。 |
| 7. Claude Code 首版挂载范围 | 当前没有适配器，安全接入能力尚未验证。 | 契约同时覆盖 Codex 与 Claude Code；首版可先实施 Codex，Claude Code 稍后通过同一挂载与派发契约接入。 | 不得把 Claude Code 写成已接好，也不得在未决定首版范围前承诺两者均可用。 |
| 8. 从何处查看 Router 进度 | 隐身已确定，进度入口交互尚未设计。 | 不进日常 Codex 会话列表；通过 Connie CLI 查看，未来观察页另行设计。 | 不得把当前观察页说成已支持 Router 进度，或为展示进度把 Router 加入日常会话列表。 |
| 9. 并发上限 | 一条流一个 Router 已确定，但机器资源与可接受负载未测量。 | 同一 Daemon 默认最多 3 条并发协作流，超出排队；实施前按机器能力再定。 | 不得写成无上限，也不得把 3 当成已冻结配置或已有性能验证。 |
| 10. 新建 Worker 的确认渠道和等待时限 | 已确定必须 `ask user` 并取得明确批准，但提示出现在哪里、多重试、多久算超时尚未规定。 | 向该协作的发起用户投递确认，优先通过 Connie CLI 或已挂载发起方会话中的可见提示。默认 30 分钟未确认视为超时，结果返回 Router，不启动进程。 | 不得改成默认同意、静默超时后启动，或把提示只写进隐身 Router 上下文。未拍板前不得把 30 分钟写成已冻结配置。 |
| 11. 获准后新 Worker 如何让用户感知 | 已确定必须是显性本地 Worker，但是否同时打开新的终端或 IDE 窗口尚未规定。 | Daemon 拉起后立即列入当前协作空间的显性 Worker，提供用户可查看和介入的明确入口，并自动挂载。不得做成第二个隐身进程。是否另开终端或 IDE 窗口，实施前再定。 | 不得以「Daemon 托管」为由对用户隐藏该会话，也不得在可见入口确定前把某种窗口行为写成已实现。 |

## 本次不做业务实施

不实现方案 3，不改现有模拟链路，不接通生产飞书，不实现真实适配器，不把文档工作扩大为代码、测试、CI 或平台配置改造。不修改现有契约 JSON，也不冻结新的 HTTP 路径。上文 CLI 命令清单是已拍板的设计名称，不是当前可运行入口，不能据此改仓库说明中的用法或验证表述。

观察页交互本次不适用，[产品设计](../product-design/PRODUCT_DESIGN.md)保持不动。对外命令和验证表述没有变化，[仓库说明](../../README.md)保持不动。本文没有运行测试、模型或端到端链路，没有新增测试通过结论。

## 文档维护与同步范围

五项基线、残留边界的决定、实施范围或运行证据变化时更新本文。实施前先由 Tony 决定涉及的残留边界，再冻结接口、数据结构与迁移设计；运行验证必须另有授权和实际记录。

按[仓库开发指南](../../AGENTS.md)中的变更同步规则核对本次写回：

| 同步项 | 本次处理 |
| --- | --- |
| 产品闭环、组件边界、技术决策 | 已同步[产品设计](../product-design/PRODUCT_DESIGN.md)、[架构](architecture.md)、[决策](decisions.md)和[文档分类](../Agents.md)。检查命令见[仓库开发指南](../../AGENTS.md)。 |
| 协议与恢复 | [协作协议](#router-协作协议)和[恢复](recovery.md)记录协作接口与对账。 |
| 数据、持久化与迁移 | SQLite 增量表及恢复边界见[存储](storage.md)。 |
| 设计来源与阅读入口 | 文档归类见[文档入口](../Agents.md)，开发约束见[仓库开发指南](../../AGENTS.md)。 |
| 实施状态与欠项 | 未决项见上文残留边界。获得实施授权后更新本文及对应设计页，不另建过程文档。 |
| 观察交互、日志、测试、CI、评审规则、对外用法 | 观察页保持原范围。测试入口与检查命令见[仓库开发指南](../../AGENTS.md)和 [tests/](../../tests/)。 |

### 阶段 2B 宿主接入点

阶段 2A 的注入接口由 `CollabDaemon` 调用。 `router.host.deliver(sessionId, delivery)` 接收用户消息和通知， `bridge.deliver(sessionId, delivery)` 接收 Worker 回复。 `bridge.steer(sessionId, turnId, instruction, workId)` 处理指定轮次的实时输入。成功返回 `{ state: 'delivered', work_id, session_id, receipt_id }`，steer 还须返回 `turn_id`。宿主以 `work_id` 去重并在其输入控制边界确认实际接收。明确拒绝可返回 `{ state: 'failed' }`，能力缺失可返回 `{ state: 'unsupported' }`。无法确认时用 `reconcileInput(sessionId, workId, turnId)` 回查带 `verified: true` 的原投递证明。

Worker 的 `bridge.reconcile(sessionId, taskId, claimId)` 返回匹配的已验证 session、task、claim 和 turn 以及原生状态。Router 的 `router.host.inspect(claimId)` 返回已核验的 claim、session、归属及运行状态。存活宿主可通过启动接口提供的 `refresh` 回调按需取得短时凭据。 `router.host.refreshCredential(sessionId, binding)` 与 `bridge.refreshCredential(sessionId, turnId, binding)` 可在对账完成后接收更新的凭据及相同范围的刷新回调。

阶段 2B 的显性 Worker 使用 Connie 终端输入桥和真实 Codex app-server。受管窗口提供人工回合、委派、接管及显式发起空间。现有普通 TUI 会话缺少控制证明，当前接口不挂载。终端离线或无可接管终端时保留明确降级。用户在分配给 Connie 的两个 Codex 配置中分别登录。双方通过受限的动态工具调用角色 CLI，由宿主提供对应短时绑定。

## Router 协作协议

`/v1/collab` 提供空间、Worker、任务、认领、审批、回执和制品接口。Daemon 通过 HTTP 拉取，声明 `ws_wakeup=false` 和 `http_fallback=true`。用户、Worker 和 Router 各用对应的短时凭据或用户登记。协作越权返回 403，原 `/v1/poll` 的鉴权和传输保留。接口见 [协作契约](../../contracts/collab-v1/index.schema.json)。路由和认证见[协作 HTTP 处理器](../../server/collab_http.go)。

浏览器的 `/v1/collab/workbench` 命名空间仅允许 `user` 角色。绑定回环地址的监听器对回环 Host、缺少 Authorization 头且匹配工作台路由的请求使用 `local-user`。显式 Authorization 和其他协作路由沿用 Bearer 鉴权。观察 cookie 一律拒绝。工作台 POST 要求 JSON 和与回环访问地址同源的 Origin，拒绝缺失 Origin 以及 `Sec-Fetch-Site: cross-site`。资源读取和写入按 owner 校验，列表按 owner 过滤。用户自由文本在响应投影时脱敏。

用户态 `GET /spaces/{space_id}/workers`（含工作台路径）保留 `worker_id`，同时返回有效会话名 `session_name` 和界面默认标签 `display_name`，当前两者同值。Worker 附着或签发附着凭证时可传入 `session_name`，任务派发可传入 `title`。名称依次采用安全的显式会话名、已绑定角色、未终态任务标题、工具名与安全目录尾段、成员 ID 短后缀。凭据按已有规则筛查，工作目录先脱敏再取尾段，成员投影省略完整目录与原生会话 ID。语义和验证范围见[工作台前端设计](../product-design/web-ui.md#用户态接口映射)。

受控协作任务分开记录 Worker 的结果摘要与 Daemon 的执行停止证据。摘要可以在执行仍在进行时保存，也可以在停止或空间结案后按任务补报。执行终态以匹配 claim、session 和 turn 的停止证据为准。结果与停止证据的终态有差异时，两份事实均保留并标记冲突。

`GET /v1/collab/daemons/{daemon}/work?after=N&limit=50` 从已完成扫描的水位开始。后续页用 `cursor=<next_page_cursor>`，省略 `after`。服务端固定本轮工作事件上界，按键继续扫描，仍可重新检查待认领项。待审申请在批准时生成新工作通知，已消费和过期的 spawn 在分页前排除。尾部按 claim 键返回在途认领。默认每段扫描 50 条，上限 100 条，JSON 响应最多 256 KiB。超大项通过 `detail_cursor` 分块读取，客户端校验完整长度及摘要。只有完整扫描后才推进 `checkpoint_after`，数值 `next_cursor` 保留为同一水位。分页游标绑定控制凭据和 `server_epoch`。Daemon 逐页写入 Inbox、处理工作并提交回执。

消息、回复和 steer 使用稳定 `work_id`。Daemon 向 `POST /v1/collab/daemons/{daemon}/receipts` 回传投递事实。成功回执绑定目标 session，steer 还绑定 turn。工作台按消息和回复的关联 ID 显示队列、投递与失败状态。Router 可用 `connie reply --message ID --text TEXT` 回复原用户消息。

受管 Daemon 声明 `host_mode`。Server 在认领与任务执行事实中保存该值，旧记录的公开投影为 `unknown`。

Worker 创建、会话和任务短时凭据均绑定签发时的 `server_epoch`。受控会话和任务凭据还绑定 `membership_epoch`。完全退出后，Daemon 为下一代次签发挂载凭据。重新挂载使旧代次凭据失效。受控宿主续期时提交原绑定的 `membership_epoch`。恢复持久摘要时，原控制端可凭同一代次、任务和 claim 的历史签发记录取得仅限该任务报告路由的新凭据。

## 已有会话自主协作

已有会话经本机私有 Unix socket 请求 Daemon 登记，随后使用限定于成员或任务的 Worker 凭据访问 Server。Server 区分 `controlled` 与 `cooperative`，并用成员代次限制两种模式下的成员和任务凭据。前者的受控宿主链路核验 proof、占用、排他、lease 和原生停止证据。后者使用逻辑会话 ID、自主收件箱、任务认领和自报结果。Server 从受控 Daemon 工作页排除自主任务和认领，工作台按证据来源投影。

成员运行 `connie attach --space SPACE_ID --name "Session name" --json` 登记当前会话，可用 `--cwd DIRECTORY` 指定申报目录。后续命令使用返回的 `session_id`，也可沿用宿主设置的 `CONNIE_COLLAB_SESSION`。认领成功后开始执行，用 `connie ask-router "问题" --session CS_ID --json` 提问，用 `connie report progress --task TASK_ID --session CS_ID --summary "进度"` 汇报。会话身份选择见[自主登记决策](decisions.md#自主登记使用显式会话身份)，完整命令见[协作 Skill](../../skills/collab/SKILL.md)。

`POST /spaces/{space_id}/cooperative-registrations` 仅接受绑定同一空间所有者和授权范围的 Daemon 凭据。Server 固定自主能力，声明 `self_pull=true`、`self_report=true`、`bind_existing=false`、`input_busy=false`、`exclusive_turn=false`、`steer_supported=false`。这里的 `input_busy` 是能力字段，实时占用未知。Daemon 通过私有 IPC 的版本发现确认 Server 支持 `cooperative_attach_v1`。CLI、Daemon 与 Server 都先对显示名做 NFC 规范化、去除首尾 ASCII 空格，再校验字符和长度。Server 按规范化后的名称比较登记与幂等请求。

`POST /tokens` 只允许 Daemon 签发最长 30 分钟的自主 Worker 凭据。签发及调用均核对 `server_epoch`、成员模式、空间、会话和 `membership_epoch`。任务凭据另绑定任务与 claim。退出后的同代次任务报告仅可读取既有 ACK。重新加入作废旧代次的所有凭据和回执访问权限。

成员用 `GET /spaces/{space_id}/workers/{worker_id}/inbox?after=N` 读取本人同代次的任务、回复和取消信息（CLI 使用 `inbox --session CS_ID --after CURSOR` 续页，使用 `inbox --session CS_ID --ack ITEM_ID` 确认收件），响应包含游标 `cursor` 和 `has_more`。每页最多 50 项、256 KiB。ACK 使用 `POST …/inbox/{item_id}/ack`，认领使用 `POST …/claims`。认领前 Daemon 通过 `cooperative-prepare` 核对成员代次、任务范围和实际目录，并保存短时任务核准。认领和报告各自持久保存请求 ID。每名成员同时只持有一项未结任务。自主派单返回 `delivery_state=waiting_for_claim`。空间为 `ready`、`running` 或 `waiting_user` 时均可派单及认领，认领保留原空间状态。对用户回复的 ACK 使自主收件箱和用户日志将该回复投影为 `delivery_state=read`。

自主结果要求 `source=self_report`、任务、claim、逻辑会话、成员代次、终态与 `work_finished=true`。首个结果关闭该执行责任并通知 Router。工作台投影 `completion_basis=self_report` 和 `self_reported_finished=true`。受控任务保留原来的摘要与停止证据通道。

cooperative steer 返回 409 `capability_unavailable`。活跃绑定冲突返回 409 `binding_conflict`，重用请求 ID 改写内容返回 409 `request_conflict`，显示名无效返回 400 `invalid_display_name`。详细字段见[协作模式](../../contracts/collab-v1/index.schema.json)。所有路径以 `/v1/collab` 为前缀。

## Router 对自主成员派单

`workers list` 提供 `display_name`、`attach_mode` 和能力。Router 以成员 ID 派单。自主任务在认领前显示等待领取，Router 通过 `reply --message QUESTION_ID --text TEXT` 答复自主成员。失联保持执行责任。未领取任务可撤销，已领取任务发送取消请求并等待自报。批准新建受控 Worker 的流程继续使用原票据和宿主核验。
