# 两端分别提交数据库事实和磁盘制品

## Server 在一个事务中初始化表和来源迁移

现行 Go 定义来自 [初始化和事务](../../server/store.go#L144-L214)及[来源迁移](../../server/observer_read.go#L18-L31)。驱动为 [modernc.org/sqlite](../../go.mod)。下表列出实际列和约束，未把业务状态拆成新列。

| 表 | 列及约束 | 索引 |
| --- | --- | --- |
| `feishu_nonce` | `app_id TEXT NOT NULL`、`nonce TEXT NOT NULL`、`expires_at INTEGER NOT NULL`。主键 `(app_id, nonce)`。 | `feishu_nonce_expiry(expires_at)` |
| `agent` | `executor_id BLOB NOT NULL`、`id BLOB NOT NULL`。主键 `(executor_id, id)`。 | 主键 |
| `task` | `id BLOB PRIMARY KEY NOT NULL`、`source_ref BLOB NOT NULL UNIQUE`、`executor_id BLOB NOT NULL`、`agent_id BLOB NOT NULL`、`state BLOB NOT NULL`。复合外键 `(executor_id, agent_id)` 引用 `agent(executor_id, id)`。迁移加入 `source_kind TEXT NOT NULL DEFAULT 'unknown'`，仅允许 `unknown`、`fixture`、`production`。 | `task_agent(executor_id,agent_id,id)`、`task_source_kind_id(source_kind,id)` |
| `artifact` | `task_id BLOB NOT NULL` 引用 `task(id)`。有 `id BLOB NOT NULL`、`hash TEXT NOT NULL`、`size INTEGER NOT NULL`、`media TEXT NOT NULL`、可空 `local_ref BLOB` 和 `storage_key TEXT`。主键 `(task_id,id)`。 | 主键 |

Server 使用一个 SQLite 连接，启用 5000 ms 忙等待、外键、FULL 同步和 immediate 写事务。当前打开参数未显式指定 WAL。Server 在制品目录探测可写性后初始化。基础建表、来源迁移和代理登记在一个事务内提交。迁移先查列是否存在，再补列，并幂等创建索引。旧行读为 `unknown`，保留原状态。新合成任务标 `fixture`，模拟访问允许旧 `unknown`，不能读写 `production`。观察查询只读 `production` 且须有受信宿主接通标志。该接通路径仍未实现到现行入口。见[任务保存与查询](../../server/store.go)、[派发](../../server/task.go)和[观察说明](../../server/OBSERVER.md)。

`task.state` 是序列化业务记录，内含任务视图、原来源与授权、派发资格、取消记录、按信封类型与业务幂等键保存的重放记录和事件。视图含原派发、`confirmation`（状态、期限和绑定摘要）、`cancel_requested`、`execution_state`、`last_event_seq`、`result` 和 `reply`。这些是 JSON 字段。初始连续水位为零，执行状态和结果为空。Server 在事件事务中更新状态、结果和模拟回执，提交成功后才回水位。事务失败时不能以成功回执清理本地队列。见[状态结构](../../server/store.go)、[事件提交](../../server/events.go)和[HTTP 回执](../../server/http.go)。

## Node 在同一数据库更新原生事实和出站投影

[Store 构造函数](../../local/store.mjs#L15-L36)设置 `busy_timeout=5000`、`journal_mode=WAL` 和 `synchronous=FULL`。CLI 要求持久路径。表均为 STRICT。

| 表 | 列及约束 | 用途 |
| --- | --- | --- |
| `LocalExecution` | `task_id TEXT NOT NULL PRIMARY KEY`、`record TEXT NOT NULL` | 持久化派发快照、启动资格、执行状态、序号、ACK、出站队列与本地输入输出记录。 |
| `NativeBinding` | `singleton INTEGER PRIMARY KEY CHECK(singleton=1)`、`record TEXT NOT NULL` | 保存当前原生注册绑定。 |
| `NativeFact` | `task_id TEXT PRIMARY KEY NOT NULL REFERENCES LocalExecution(task_id)`、可空 `owner_thread TEXT`、`thread_id TEXT`、`turn_id TEXT`，以及 `record TEXT NOT NULL`。唯一约束 `(thread_id,turn_id)`，唯一索引 `NativeUnresolvedThread(owner_thread)`。 | 保存领取、实际线程与轮次、中断和终态证据。未决线程排他，已知映射用实际线程和轮次识别。 |

本地写事务使用 `BEGIN IMMEDIATE` 和同步回调。原生日志更新及 `LocalExecution` 投影共用事务；投影可产生状态、结果和出站信封。提交失败回滚，不能发出依赖该提交的执行操作。网络 I/O 在事务之外，包括制品的 HTTP 下载和发布。原生宿主 RPC `openThread`、`startTurn`、`interrupt` 和 `reconcile` 也在事务之外。见[原生调用](../../local/daemon.mjs#L270-L369)、[本地启动](../../local/daemon.mjs#L602-L636)及[制品传输](../../local/artifacts.mjs#L163-L178)。重开时以原数据库和保留的 ACK 水位恢复。见[本地 Store](../../local/store.mjs)和[daemon](../../local/daemon.mjs)。

当前 CLI 的 fake 路径在同步事务中调用 `adapter.start`。`observe()` 也在同步事务中投影合成事实、调用 fake 的 `adapter.interrupt` 并暂存输出。fake 接缝不得加入 SQLite 回滚无法撤销的外部执行副作用。接入真实执行时，通过 `Daemon` 构造函数的 `nativeHost` 参数注入可信原生宿主，由原生路径在 SQLite 事务外发起 RPC。见 [fake 启动](../../local/daemon.mjs#L626-L636)和[合成观察](../../local/daemon.mjs#L532-L592)。

Connie 技术设计 v0.12 和首片实施任务书只画出 `LocalExecution`。现行代码增加 `NativeBinding` 和 `NativeFact`，仍使用执行端自己的同一个 SQLite。早期独立原生日志库不提供所需跨记录原子性。Server 的来源迁移和防重放表也超出早期三实体示意。

## 制品字节由各端的磁盘目录管理

- Server 接收已验证输入种子，或先保存输出清单、再接收字节。`storage_key` 由 Server 生成，发布后才用于读回。清单上的 `local_ref` 是执行端引用，不能当作 Server 路径。任务内制品 ID 跨输入和输出唯一，摘要与元数据限制重放。
- 两端限制通过制品路径越出受管根。Node 显式拒绝符号链接根和文件。Go 对配置目录取绝对路径，通过 `os.OpenRoot` 限制读取，要求存储键是单文件名且文件为普通文件。当前 Go 入口未显式拒绝符号链接根。Server 在根内暂存并验证长度和 SHA-256，按任务串行约束发布和配额。执行端验证下载字节，仅从受管路径收集并暂存输出。当前限制为单制品 32 MiB、单任务累计 64 MiB。
- 文件字节不存入业务表。上传失败或尚未发布的清单不能读取，引用它的结果尚不具备提交条件。重传复用原清单和字节。文件暂存和 SQLite 提交分别可能失败。残留的未引用文件无法证明结果持久化。Server 读回制品需要已提交的 `storage_key` 及验证通过的文件。daemon 补报本地结果需要已提交的 `LocalExecution` 记录引用对应清单和出站结果。见[本地暂存](../../local/artifacts.mjs#L129-L160)。数据库和制品目录分别保留，跨端只传元数据与所需字节。

实现见 [Server 制品](../../server/artifacts.go)、[Server 根目录初始化](../../server/store.go)、[Node 制品](../../local/artifacts.mjs)及 [F1 模拟传输](transport.md)。配额与摘要是当前约束。磁盘耗尽、备份恢复和容量基线仍待验证。本次未启动数据库或运行用例。字段、迁移或发布边界变化时，同步更新本页及相关测试。


## Router 本地协作增量表

Server 在已有 SQLite 内维护 `collab_space`、`collab_worker`、`collab_task`、`collab_claim`、`collab_spawn`、`collab_event`、`collab_token` 和 `collab_request`。认领和幂等请求有唯一约束，凭据存摘要。本地 Daemon 维护 `CollabRouter`、`CollabWorker`、`CollabQueue`、`CollabLaunch` 与 `CollabOutbox`。既有 F1 表和单例 `NativeBinding` 保留。迁移与补报由进程内 L1 覆盖，真实宿主行为待 L2。

已清洗的显式会话名和任务标题分别保存为现有 Worker 与任务 JSON 的可选字段。旧记录直接参与名称推导，无需回填。推导出的名称只出现在用户投影中。

## 受管实例文件

管理层在 `CONNIE_HOME` 下分别保存启动身份、配置、数据、日志和运行记录。SQLite 业务表沿用现有定义。受管 Daemon 的本地游标以 Daemon 注册身份关联，同一实例成功改用其他回环端口后仍可恢复游标。见[本机冷启动和发布](cold-start.md)。

阶段 2A 复用 `collab_event` 分别保存结果、执行证据和投递回执。任务 JSON 记录 `result_received`、`execution_stopped` 及冲突标记。重开时从原结果和停止事件回填事实。旧摘要单独结案的数据保留既有终态，随后可补收匹配的停止证据。

`CollabInbox` 先保存分页工作及稳定投递身份，送达后保留去重记录。状态和待发回执在同一个 SQLite 事务保存。 `CollabOutbox` 持久记录退避、错误分类和隔离证据，扫描水位及上次 Server 代次也保存在本地协作库。

阶段 2B 在本地协作库增加 `CollabHost`。它保存 Router 原生线程映射、启动意图、投递回执和 Worker 终态证据。调用前保存可能已送出的身份，终态与回执来自关联的原生事件或 RPC 回复。凭据与终端输入缓冲留在进程内。Server 将宿主模式存入现有 claim/task JSON。

`CollabHost` 的待补报摘要和原生终态共用记录，`report_state` 在报告确认后从 `pending` 变为 `accepted`。服务端从相同控制端的历史任务签发记录核对补报绑定。工作扫描按索引查找仍可消费的 spawn。

协作库打开时为恢复候选、待重签、Worker 队列和待发回执幂等建立索引。工作分页按本页的认领查询回执，轮询前只读取待恢复的状态。待发回执按有序小批读取，同一认领或投递的退避仍阻塞后续回执。已有行直接参与索引，无需重写记录。

Server 的 `collab_credentials` 可提供 `bearer_segments`，值为原凭证中斜线数加一。受管安装创建的十六进制凭证填写 `1`。用户响应在业务事务提交后按登记段数筛选自由文本，并批量查验候选的 Server 签发凭证摘要。只有摘要的旧登记仍支持任意段数，在事务外进行内存匹配。

## 自主成员及 CLI 状态

Server 在 `collab_worker` 保存模式、显示名、逻辑会话、成员代次和本地登记摘要。已知来自原有受控注册的记录幂等补齐元数据。保留原活跃会话唯一索引和旧任务证据。`collab_retained_registration` 保留旧登记摘要，阻止同一会话使用旧密钥再次加入。任务查询和收件箱使用成员索引。认领、报告、取消及退出与对应请求记录在 SQLite 事务内提交。

Daemon 的 `CollabRegistration` 持久化登记摘要、空间、逻辑会话和成员代次。自主记录独立于受控宿主队列。CLI 每个会话在 `$CONNIE_HOME/sessions/<instance>/<session>/` 下保存一个 `0600` 绑定文件。绑定文件保存成员凭据、独立任务凭据、未确认收件项、拉取位置、确认游标及待确认的原始请求。目录权限为 `0700`。SQLite 事务提供会话级跨进程文件锁，文件用独占暂存、文件同步和原子替换提交，再同步父目录。退出完成后绑定只保留七日回执，过期回执在使用时清理。

## Stage B 本机协作状态

Go Daemon 复用现有 `Collab*` 严格表、JSON 字段和独占 session 索引，以单连接启用 WAL、FULL 和 5 秒 busy timeout。`CollabOutbox/cursor` 同时保存完整 checkpoint 和已落盘页的续页游标。新增本机 session、claim 恢复、ACK 与诊断记录，详见 [Stage B 运行说明](go-stage-b.md)。

受控 Worker 的认领请求与宿主启动在 `CollabQueue` 使用不同持久状态。Go 在 `CollabHost` 保存允许无摘要的停止事实，核对出站 ACK 后确认释放同一 claim 的 Worker 预留。
