# 任务协议确认连续已提交的事实

## 信封保留业务身份和执行目标

现行版本为 `1`。[任务模式](../../contracts/v1.schema.json)定义 `dispatch`、`confirmation`、`cancel_request`、`status`、`result`、`artifact_manifest`、`sync` 七种信封。信封含 `version`、`type`、`message_id` 和 `payload`。业务载荷使用 `task_id`、`idempotency_key` 和 `content_hash`。Go 和 Node 拒绝不合规 JSON，按 [F1 契约备注](contract-notes.md)核对类型与规范化摘要。摘要绑定执行目标、指令、输入制品与执行约束。确认摘要另绑定任务与期限。

目标由 `executor_id`、`agent_id` 和模式标识。`bind_existing` 要求指定原生线程并核对能否安全接入。`create_managed` 表达显式新建，派发不预填线程。两者都保留原始目标快照。执行回报另带实际 `threadId` 和 `turnId`。取消引用原目标，由执行端查实际映射。

## HTTP 入口按作用域返回明确回执

现行接口见 [HTTP 处理器](../../server/http.go)和 [F1 模拟传输](transport.md)。任务查询和轮询使用 GET，业务信封使用受限 JSON。错误返回 `code` 和 `message`。路径中的 ID 按单个段编码，服务端对分段后的值解码一次。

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

执行端 Bearer 不能调用 fixture 入口。关闭模拟时 fixture 返回 404，已保存的合成任务也不可经执行接口访问。JSON 信封上限 1 MiB，ID 或引用上限 1 KiB。轮询返回有序批次，daemon 整批接收后处理启动资格。细节见[传输说明](transport.md)。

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

连接内用认证身份和 `message_id` 检查同标识内容冲突。换连接后业务去重仍依赖当前任务下的类型和 `idempotency_key`，并校验原内容。状态和结果从序号 1 开始连续保存。Server 在提交后返回当前连续 ACK 水位。daemon 只清理该水位及之前的出站事件。发送结果不明时原样重传，不能为重传改序号或幂等键。

`sync` 携带本地快照序号和已知的连续水位。它不消耗事件序号。若快照领先，Server 只按已有前缀给 ACK，不能用快照填补缺口或推进终态。daemon 补发原事件，并验证水位不越过已生成的序号。Server 在首个结果事务记模拟回执；重放抑制第二次回复。见 [HTTP 幂等与回执](../../server/http.go)、[任务记录](../../server/store.go)、[事件判断](../../server/events.go)和[本地发送](../../local/daemon.mjs)。

## 真实适配器需要额外验证

- 现行 CLI 只接受 `--adapter fake` 和持久化数据库路径。`--once` 完成一轮即退出，省略时持续轮询。`CONNIE_FAKE_OUTCOME` 选择 `succeeded`、`failed`、`unknown` 或 `hold`。fake 只生成合成执行事实。见 [CLI](../../local/cli.mjs)和 [fake](../../local/fake.mjs)。
- [受控宿主](../../local/controlled-host.mjs)使用私有管道启动指定二进制的 app-server stdio 子进程。它核查连接版本、线程返回的隔离策略和工作目录。执行操作需要当前可信连接以及精确的任务、注册和适用的线程及轮次证据。接入真实执行时须校验执行能力和有效隔离，并在领取到释放期间维持排他。已有线程需核对旧执行者已退出或首次持有已获证实。见[候选准入](../../local/app-server-adapter.mjs#L42-L58)。只读策略无法证明工具彻底禁用。原生制品保持 `not_connected`。
- [Codex 能力探测](../../local/codex-capabilities.mjs)独立解析 CLI SemVer、命令能力与隔离配置登录态。[受控原生冒烟](../../local/core-smoke.mjs)将实际 CLI 版本与审批绑定。协作宿主复用 [app-server 传输](../../local/app-server-transport.mjs)，启动前核对 schema、初始化身份、有效配置和线程策略。exec 兼容模式由用户显式选择，按已保存原生会话 ID 续接。真实模型、恢复与可见终端仍待 L2。
- 两机 WSS 和 HTTPS 属于 Connie 技术设计 v0.12。当前跨端通信为 HTTP 轮询、回报和制品传输。生产飞书尚未接通。两机部署和实际 app-server 协议尚待验证。

接口、状态语义或证据边界变化时，维护者同步本页、模式、[恢复](recovery.md)及相关测试。

## Router 协作协议

`/v1/collab` 提供空间、Worker、任务、认领、审批、回执和制品接口。Daemon 通过 HTTP 拉取，声明 `ws_wakeup=false` 和 `http_fallback=true`。用户、Worker 和 Router 各用对应的短时凭据或用户登记。协作越权返回 403，原 `/v1/poll` 的鉴权和传输保留。接口见 [协作契约](../../contracts/collab-v1/index.schema.json)。检查命令见[仓库开发指南](../../AGENTS.md)。

浏览器的 `/v1/collab/workbench` 命名空间仅允许 `user` 角色。绑定回环地址的监听器对回环 Host、缺少 Authorization 头且匹配工作台路由的请求使用 `local-user`。显式 Authorization 和其他协作路由沿用 Bearer 鉴权。观察 cookie 一律拒绝。工作台 POST 要求 JSON 和与回环访问地址同源的 Origin，拒绝缺失 Origin 以及 `Sec-Fetch-Site: cross-site`。资源读取和写入按 owner 校验，列表按 owner 过滤。用户自由文本在响应投影时脱敏。

用户态 `GET /spaces/{space_id}/workers`（含工作台路径）保留 `worker_id`，同时返回有效会话名 `session_name` 和界面默认标签 `display_name`，当前两者同值。Worker 附着或签发附着凭证时可传入 `session_name`，任务派发可传入 `title`。名称依次采用安全的显式会话名、已绑定角色、未终态任务标题、工具名与安全目录尾段、成员 ID 短后缀。凭据按已有规则筛查，工作目录先脱敏再取尾段，成员投影省略完整目录与原生会话 ID。语义和验证范围见[工作台前端设计](web-ui.md#用户态接口映射)。

受控协作任务分开记录 Worker 的结果摘要与 Daemon 的执行停止证据。摘要可以在执行仍在进行时保存，也可以在停止或空间结案后按任务补报。执行终态以匹配 claim、session 和 turn 的停止证据为准。结果与停止证据的终态有差异时，两份事实均保留并标记冲突。

`GET /v1/collab/daemons/{daemon}/work?after=N&limit=50` 从已完成扫描的水位开始。后续页用 `cursor=<next_page_cursor>`，省略 `after`。服务端固定本轮工作事件上界，按键继续扫描，仍可重新检查待认领项。待审申请在批准时生成新工作通知，已消费和过期的 spawn 在分页前排除。尾部按 claim 键返回在途认领。默认每段扫描 50 条，上限 100 条，JSON 响应最多 256 KiB。超大项通过 `detail_cursor` 分块读取，客户端校验完整长度及摘要。只有完整扫描后才推进 `checkpoint_after`，数值 `next_cursor` 保留为同一水位。分页游标绑定控制凭据和 `server_epoch`。Daemon 逐页写入 Inbox、处理工作并提交回执。

消息、回复和 steer 使用稳定 `work_id`。Daemon 向 `POST /v1/collab/daemons/{daemon}/receipts` 回传投递事实。成功回执绑定目标 session，steer 还绑定 turn。工作台按消息和回复的关联 ID 显示队列、投递与失败状态。Router 可用 `connie reply --message ID --text TEXT` 回复原用户消息。

受管 Daemon 声明 `host_mode`。Server 在认领与任务执行事实中保存该值，旧记录的公开投影为 `unknown`。

Worker 创建、会话和任务短时凭据均绑定签发时的 `server_epoch`。受控会话和任务凭据还绑定 `membership_epoch`。完全退出后，Daemon 为下一代次签发挂载凭据。重新挂载使旧代次凭据失效。受控宿主续期时提交原绑定的 `membership_epoch`。恢复持久摘要时，原控制端可凭同一代次、任务和 claim 的历史签发记录取得仅限该任务报告路由的新凭据。

## 已有会话自主协作

`POST /spaces/{space_id}/cooperative-registrations` 仅接受绑定同一空间所有者和授权范围的 Daemon 凭据。Server 固定自主能力，声明 `self_pull=true`、`self_report=true`、`bind_existing=false`、`input_busy=false`、`exclusive_turn=false`、`steer_supported=false`。这里的 `input_busy` 是能力字段，实时占用未知。Daemon 通过私有 IPC 的版本发现确认 Server 支持 `cooperative_attach_v1`。CLI、Daemon 与 Server 都先对显示名做 NFC 规范化、去除首尾 ASCII 空格，再校验字符和长度。Server 按规范化后的名称比较登记与幂等请求。

`POST /tokens` 只允许 Daemon 签发最长 30 分钟的自主 Worker 凭据。签发及调用均核对 `server_epoch`、成员模式、空间、会话和 `membership_epoch`。任务凭据另绑定任务与 claim。退出后的同代次任务报告仅可读取既有 ACK。重新加入作废旧代次的所有凭据和回执访问权限。

成员用 `GET /spaces/{space_id}/workers/{worker_id}/inbox?after=N` 读取本人同代次的任务、回复和取消信息，响应包含游标 `cursor` 和 `has_more`。每页最多 50 项、256 KiB。ACK 使用 `POST …/inbox/{item_id}/ack`，认领使用 `POST …/claims`。认领前 Daemon 核对实际目录并保存短时任务核准。每名成员同时只持有一项未结任务。自主派单返回 `delivery_state=waiting_for_claim`。空间为 `ready`、`running` 或 `waiting_user` 时均可派单及认领，认领保留原空间状态。对用户回复的 ACK 使自主收件箱和用户日志将该回复投影为 `delivery_state=read`。

自主结果要求 `source=self_report`、任务、claim、逻辑会话、成员代次、终态与 `work_finished=true`。首个结果关闭该执行责任并通知 Router。工作台投影 `completion_basis=self_report` 和 `self_reported_finished=true`。受控任务保留原来的摘要与停止证据通道。

cooperative steer 返回 409 `capability_unavailable`。活跃绑定冲突返回 409 `binding_conflict`，重用请求 ID 改写内容返回 409 `request_conflict`，显示名无效返回 400 `invalid_display_name`。详细字段见[协作模式](../../contracts/collab-v1/index.schema.json)。所有路径以 `/v1/collab` 为前缀。

## Stage B Go CLI 与 Daemon

Go Daemon 沿用协作 `/work` 分页及 256 KiB 页预算。Go CLI 读取收件箱时返回 `items`、`cursor` 和 `has_more`，通过 `inbox --after CURSOR` 续页及 `inbox --ack ITEM_ID` 确认收件。Daemon 在认领前通过 `cooperative-prepare` 核对成员代次、任务范围和本机目录。详见 [Stage B 运行说明](go-stage-b.md)。

Go 受控任务可用 `kind=failed` 与 `evidence.not_started=true` 结算仍没有轮次的原 claim。证据须绑定原 task、claim 和 session，且本机持久状态须证明尚未调用宿主启动。若取消已锁存，Server 结算为 `cancelled`，否则为 `failed`。协作凭据因过期或 Server 代次失效时，Server 在原 403 响应附带 `X-Connie-Credential-Stale: true`。
