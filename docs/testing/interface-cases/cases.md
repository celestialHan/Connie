# 组件接口用例以可观察结果为准

下表从当前实现、现有测试断言和契约提取。行号对应本计划的源码基线。测试引用说明已有断言范围。本轮只读核对，未运行用例。标为「源码限定」的分支缺少对应的直接断言，仍待验证。执行条件见[质量规范](../README.md)。

## A. 请求必须满足接口前置条件

| 用例 | 接口 | 前置条件 | 预期可观察结果 | 实现来源 | 现有测试与边界 |
| --- | --- | --- | --- | --- | --- |
| 健康检查 | `GET /healthz` | 数据库可探测，制品目录可创建、关闭和删除探针 | 无需 Bearer，返回 200 和 `{"ok":true}`。其他方法返回 405。 | [http.go:173–189](../../../server/http.go#L173-L189) | [仓库说明](../../../README.md)有同树 GET 运行记录。未定位到对应探针失败或 405 测试断言。 |
| 凭据分域 | `/fixture/feishu`、`/v1/poll` | 模拟开启，分别使用执行端、入口或范围外凭据 | 入口和执行端凭据不可互用。错域返回 401。已认证但范围不符返回 403。仅接受一个有效的 Bearer 授权头。 | [http.go:77–87](../../../server/http.go#L77-L87)、[191–218](../../../server/http.go#L191-L218) | [server_test.go:139–160](../../../server/server_test.go#L139-L160)，合成凭据经实际处理器。授权头数量为源码限定。 |
| 请求体边界 | `POST /fixture/feishu` | 使用合成入口认证，改变内容类型、编码或长度 | 使用 JSON 和 identity 编码或省略编码。错误类型或编码返回 415，超过信封限制返回 413，重复 JSON 键返回 400。 | [http.go:88–129](../../../server/http.go#L88-L129)、[errors.go:11–25](../../../server/errors.go#L11-L25)、[传输契约](../../design-docs/transport.md) | [boundaries_test.go:16–41](../../../server/boundaries_test.go#L16-L41)，处理器边界测试，不启动数据库。 |
| 轮询登记范围 | `GET /v1/poll` | 已认证，查询提供执行端和代理组合 | 两个查询键各出现一次。重复键返回 400。登记不匹配返回 403。 | [http.go:310–323](../../../server/http.go#L310-L323) | [server_test.go:158–160](../../../server/server_test.go#L158-L160)，合成登记。 |
| 本地调用及输入校验 | `node local/cli.mjs daemon`、轮询响应和输入下载 | 提供七个带值选项。测试替身返回无效批次、403 或错误输入摘要。 | CLI 拒绝错误子命令、缺失或重复选项、非 `fake`、`:memory:` 和错误令牌格式。畸形响应不创建启动记录，403 停止轮询，错误输入摘要阻止启动。 | [cli.mjs:28–47](../../../local/cli.mjs#L28-L47)、[daemon.mjs:729–750](../../../local/daemon.mjs#L729-L750) | [local.test.mjs:375–418](../../../local/local.test.mjs#L375-L418)覆盖响应与输入。参数矩阵为源码限定。使用合成执行。 |
| 配置校验 | `ParseConfig` | 提供合法配置及改坏的样本 | 合法配置保留代理登记和默认期限。重复代理、未知字段、重叠凭据和越界期限返回解析错误。 | [config.go:68–120](../../../server/config.go#L68-L120) | [boundaries_test.go:151–169](../../../server/boundaries_test.go#L151-L169)，配置解析测试。 |

## B. 响应区分错误类别

| 用例 | 接口 | 前置条件 | 预期可观察结果 | 实现来源 | 现有测试与边界 |
| --- | --- | --- | --- | --- | --- |
| 确认门返回具体错误 | `POST /fixture/feishu`、`POST /v1/events` | 合成任务等待确认。分别使用错误身份、错误绑定、过期确认或提前报事件。 | 错凭据 401、越权 403，两者代码均为 `unauthorized`。错误绑定 409 `conflict`，提前报事件 409 `not_ready`，到期 410 `expired`。 | [errors.go:11–25](../../../server/errors.go#L11-L25)、[task.go:60–83](../../../server/task.go#L60-L83)、[events.go:5–12](../../../server/events.go#L5-L12) | [server_test.go:139–175](../../../server/server_test.go#L139-L175)，模拟确认。 |
| 路由与方法错误 | `/fixture/*`、`/healthz` | 关闭模拟或对健康路由使用非 GET | 关闭模拟时入口返回 404 `not_found`。健康检查错方法返回 405 `method_not_allowed`。 | [http.go:173–199](../../../server/http.go#L173-L199)、[errors.go:16–17](../../../server/errors.go#L16-L17) | [boundaries_test.go:23–25](../../../server/boundaries_test.go#L23-L25)覆盖 404。405 为源码限定。 |
| 飞书验证保持默认 HTTP 边界 | `VerifyFeishu`、默认 `ServeHTTP` | 构造无效签名、消息格式或超限投递。另将合成飞书投递交给默认处理器。 | 验证方法返回对应错误，无效输入不消耗 nonce。默认处理器对该投递返回 404。 | [feishu.go:80–115](../../../server/feishu.go#L80-L115)、[http.go:191–235](../../../server/http.go#L191-L235) | [feishu_test.go:105–155](../../../server/feishu_test.go#L105-L155)、[197–200](../../../server/feishu_test.go#L197-L200)。合成向量。生产 webhook 未接通。 |

## C. 状态、幂等与副作用按证据推进

| 用例 | 接口 | 前置条件 | 预期可观察结果 | 实现来源 | 现有测试与边界 |
| --- | --- | --- | --- | --- | --- |
| 连接内重用消息 ID | `receiveMessage`、HTTP 信封入口 | 同连接同凭据使用原消息 ID，随后改变信封内容 | 相同消息进入业务重放检查。原 ID 对应不同摘要时返回 `conflict`，不再提交。新的连接有独立记录。 | [http.go:33–60](../../../server/http.go#L33-L60) | [boundaries_test.go:101–126](../../../server/boundaries_test.go#L101-L126)，连接上下文和提交替身。 |
| 同任务重放 | 合成派发、任务视图 | 任务已登记，重放相同内容或提交重算后的不同摘要 | 相同内容只报告现状。不同摘要返回 409 `hash_conflict`。 | [task.go:8–59](../../../server/task.go#L8-L59)、[errors.go:18](../../../server/errors.go#L18) | [contract-test.mjs:93–106](../../../tests/integration/contract-test.mjs#L93-L106)为契约断言。[wire_test.go:20–83](../../../server/wire_test.go#L20-L83)核对哈希向量，范围限于线格式。 |
| 确认绑定及单次消费 | `POST /fixture/feishu` | 任务已有待确认记录。使用匹配的可信来源、任务、目标、输入和原期限。 | 匹配批准开放派发。修改绑定或消费后改决定返回冲突。原决定重放保持已保存状态。 | [task.go:20–93](../../../server/task.go#L20-L93) | [contract-test.mjs:108–140](../../../tests/integration/contract-test.mjs#L108-L140)检查绑定条件。[server_test.go:161–197](../../../server/server_test.go#L161-L197)检查模拟回调和重开。 |
| 取消、运行与结果竞态 | `/fixture/feishu`、`/v1/events` | 已请求取消，有匹配的运行和结果证据。用同一数据库重开后再次提交结果。 | 乱序事件冲突。保留取消请求和成功结果。重放保持连续水位，模拟发送器只调用一次。 | [events.go:5–80](../../../server/events.go#L5-L80)、[http.go:389–405](../../../server/http.go#L389-L405) | [server_test.go:211–272](../../../server/server_test.go#L211-L272)检查并发、重开和调用计数。重放日志 `reply.replay_suppressed` 由源码说明。 |
| 未知执行跨重开保持未决 | `POST /v1/events`、轮询及任务读取 | 执行回执丢失，已提交 `unknown`。重开后只收到终态 sync 提示。 | 水位保持 2，执行仍未知，无结果或回执。轮询不重新派发。 | [events.go:17–31](../../../server/events.go#L17-L31)、[138–160](../../../server/events.go#L138-L160) | [server_test.go:443–472](../../../server/server_test.go#L443-L472)，合成状态和实际存储重开。 |
| 本地回写事务失败 | 本地队列 flush 和重开 | SQLite ACK 提交失败，原出站记录尚未确认 | 原出站信封仍在，重开后原样重放。只在确认后清空。 | [daemon.mjs:638–667](../../../local/daemon.mjs#L638-L667)、[695–711](../../../local/daemon.mjs#L695-L711) | [local.test.mjs:304–335](../../../local/local.test.mjs#L304-L335)，实际本地 SQLite、模拟对端。 |
| 中断回执与坏批次 | 本地轮询周期、ingest | 中断只收到回执，或批次中含错误摘要和冲突目标 | 只收到回执时仍运行，匹配的终态证据到达后才结束。坏批次整体拒绝，保留旧派发。 | [daemon.mjs:448–475](../../../local/daemon.mjs#L448-L475)、[556–575](../../../local/daemon.mjs#L556-L575) | [local.test.mjs:337–373](../../../local/local.test.mjs#L337-L373)，模拟适配器。 |

## D. 执行入口有各自的验证范围

| 用例 | 接口 | 前置条件 | 预期可观察结果 | 实现来源 | 现有测试与边界 |
| --- | --- | --- | --- | --- | --- |
| Go 进程入口 | `connie-server` | 提供 `-listen`、`-db`、`-artifacts`、`-config` 和可用地址 | 缺参数在监听前失败。成功调用 `net.Listen` 后记录 `http.listening`。 | [main.go:29–68](../../../server/internal/app/server.go#L37) | [仓库说明](../../../README.md)记录同树真实进程。未定位到缺参数的直接进程测试。 |
| Node 单轮与合成结果 | `node local/cli.mjs daemon`、`--once` | 直接启动入口，使用 `fake` 和合成任务 | `import.meta.main` 保护直接入口。`--once` 在一轮结束后退出。可用 `CONNIE_FAKE_OUTCOME` 选合成结果。 | [cli.mjs:49–84](../../../local/cli.mjs#L49-L84)、[fake.mjs:6–10](../../../local/fake.mjs#L6-L10)、[传输契约](../../design-docs/transport.md) | [local.test.mjs:186–210](../../../local/local.test.mjs#L186-L210)检查默认成功和回写重放。[仓库说明](../../../README.md)记录单轮模拟进程证据。 |
| 适配器协议证据 | 适配器 `interrupt`、协议帧 | 有精确的会话和轮次授权，收到空回执后再收到对应中断终态 | 错误或已使用的授权被拒绝。空回执只表示受理。匹配中断证据产生取消终态。 | [app-server-adapter.mjs:406–429](../../../local/app-server-adapter.mjs#L406-L429) | [app-server-adapter.test.mjs:327–348](../../../local/app-server-adapter.test.mjs#L327-L348)，协议替身。默认 Node 套件之外，未验证真实模型。 |

[`core-smoke.mjs` 第 208–238 行](../../../local/core-smoke.mjs#L208-L238)是受控原生冒烟入口，设计为启动一个真实模型轮次。它需要单独授权，在默认安装和本轮接口验收范围之外。[`http-l1.mjs`](../../../tests/integration/http-l1.mjs)在显式回环许可下启动真实 Go Server 与 Node Daemon，执行宿主使用 mock。当前沙箱因监听返回 `EPERM` 未进入闭环。协作 L1 需显式回环许可；真实 Codex 的 L2 验证仍待独立宿主验收。

## E. 合成数据与生产来源隔离

| 用例 | 接口 | 前置条件 | 预期可观察结果 | 实现来源 | 现有测试与边界 |
| --- | --- | --- | --- | --- | --- |
| 关闭模拟后隔离旧任务 | 入口、任务读取、轮询、事件及制品接口 | 模拟任务已持久化，使用同一数据关闭模拟并重开 | 入口和任务视图 404，已登记执行端轮询返回空消息。事件和制品访问旧模拟任务返回 404。 | [http.go:191–199](../../../server/http.go#L191-L199)、[324–327](../../../server/http.go#L324-L327)、[353–375](../../../server/http.go#L353-L375) | [server_test.go:474–491](../../../server/server_test.go#L474-L491)检查模式切换、恢复与轮询。[boundaries_test.go:23–25](../../../server/boundaries_test.go#L23-L25)检查读取 404。 |
| 生产标签在模拟重开时受保护 | 模拟任务、轮询、事件和制品接口 | 测试为任务设置 `production` 标签，用两种模式分别重开 | 读取及写入路径不暴露该任务，轮询为空。模拟登记冲突不覆盖原任务或制品。 | [store.go:287–310](../../../server/store.go#L287-L310)、[task.go:185–205](../../../server/task.go#L185-L205)、[观察说明](../../../server/OBSERVER.md) | [observer_test.go:100–174](../../../server/observer_test.go#L100-L174)，人工标记数据，生产集成未接通。 |
| 模拟回执无真实外发 | 示例配置、任务视图 `reply.state` | 示例启用模拟和确认。模拟发送结果配置为 `sent`。 | 任务获得匹配确认后才具备派发资格。结果回写记录模拟回执。 | [config.example.json:2–17](../../../config.example.json#L2-L17)、[events.go:55–80](../../../server/events.go#L55-L80)、[传输契约](../../design-docs/transport.md) | [server_test.go:181–198](../../../server/server_test.go#L181-L198)检查派发门。[仓库说明](../../../README.md)记录同树模拟回执。Compose 只静态审阅，合成循环不构成端到端或生产证据。 |

## F. 任务状态与观察来源可区分

| 用例 | 接口 | 前置条件 | 预期可观察结果 | 实现来源 | 现有测试与边界 |
| --- | --- | --- | --- | --- | --- |
| 确认依据随任务视图返回 | `GET /fixture/tasks/{id}`、合成确认 | 已登记需确认的合成任务 | 视图带 `confirmation.expires_at` 和 `confirmation.binding_hash`。确认使用已保存的值。 | [task.go:60–75](../../../server/task.go#L60-L75)、[传输契约](../../design-docs/transport.md) | [server_test.go:149–174](../../../server/server_test.go#L149-L174)检查期限、错误绑定和过期。 |
| 旧来源迁移保留状态 | SQLite 重开、观察来源标签 | 旧任务缺少来源列，再次初始化并重开 | 旧任务标为 `unknown`，状态原样保留，来源索引存在。新合成任务使用 `fixture`。 | [初始化入口](../../../server/store.go#L144-L184)、[观察说明](../../../server/OBSERVER.md) | [observer_test.go:78–115](../../../server/observer_test.go#L78-L115)，合成旧数据和实际存储。生产来源需由受信集成接入。 |
| 观察与业务认证分开 | `/observe/v1`、`/fixture/`、`/v1/` | 自定义宿主注入观察策略。携带观察 cookie 请求业务路径。 | 观察路由单独处理。业务路由带观察 cookie 时拒绝。当前可执行文件不注入观察策略。 | [http.go:147–157](../../../server/http.go#L147-L157)、[main.go:47–68](../../../server/internal/app/server.go#L78)、[观察说明](../../../server/OBSERVER.md) | [observer_test.go:218–235](../../../server/observer_test.go#L218-L235)检查会话和业务拒绝。测试注入策略，生产观察来源未接通。 |

接口契约、来源标签或断言变化时，变更作者更新对应行和验证边界。独立评审者检查引用及执行证据。

## G. 工作台真实数据与离线状态机

| 前置与入口 | 可观察结果 | 证据 |
| --- | --- | --- |
| 回环工作台，源站和空间存在，进入 hash 深链 | 还原项目、Tab、条目及返回来源。外站或未知项目停在不可用，非法子参数局部回退。 | **L1 离线验证**，[workbench.test.mjs](../../../web/workbench.test.mjs) |
| 切项目且前一项目响应晚到 | 旧请求被取消或忽略，页面保持当前项目数据。 | **L1 离线验证**，[workbench.test.mjs](../../../web/workbench.test.mjs) |
| 用户态读取和提交 | 真空结果、403、未接通与网络失败分别显示。请求省略观察 cookie，状态和错误没有凭证或审批票据。 | **L1 离线验证**，[workbench.test.mjs](../../../web/workbench.test.mjs)、[collab_test.go](../../../server/collab_test.go) |
| `/v1/collab/workbench` 的全部 GET/POST | Router、Worker、Daemon 返回 403。访问他人资源返回 403，本人集合无记录时返回空列表。拒绝请求无任务、事件、幂等或审批变化，原角色接口保持可用。 | **L1 离线验证**，`TestCollabL1WorkbenchRoleIsolation`、`TestCollabL1WorkbenchUserRoutes` |
| 用户读取携带凭证的目标、指令、提问、结果摘要或审批理由 | Bearer 形态及已知凭证替换为 `[redacted]`，保留公开标识、摘要、审批和启动状态。 | **L1 离线验证**，`TestCollabL1UserProjectionRedactsCredentials` |
| 回环工作台免头访问及 POST Origin | 实际绑定地址和回环 Host 满足条件时使用本机用户。显式错误凭证、通配监听免头、观察 cookie、缺失 Origin、跨站 Origin 和跨站 Fetch Metadata 返回 403。同源 JSON POST 继续校验审批绑定和幂等。 | `TestCollabL1LoopbackWorkbench` |
| 用户明确批准或拒绝 | 保留原绑定与请求 ID。410 为过期，409 需核对，超时为结果未知。批准结果与启动证据分别显示，票据过期优先显示「已过期」。 | **L1 离线验证**，[workbench.test.mjs](../../../web/workbench.test.mjs) |
| 工作台自动同步、页面隐藏与读写重叠 | 各视图每轮读取成功后等待 2 秒。失败退避至最多 15 秒，恢复成功后回到 2 秒。页面隐藏时取消读取，重新可见时遵守剩余退避时间。提交期间暂停轮询，草稿、输入焦点、选区方向、展开状态和滚动位置得到保留。 | **L1 离线验证**，[workbench.test.mjs](../../../web/workbench.test.mjs) |
| 后台回查历史启动审批，或与手动回查重叠 | 慢回查期间新消息照常显示，切视图取消后台回查。拒绝或过期的申请停止自动回查。已批准且票据未过期的申请在无 `worker_id` 的 `started` 或 `unknown` 时继续回查，在 `failed`、`bound` 或带 `worker_id` 的 `started` 时停止。已批准的票据过期后也停止自动回查，仍可手动回查。同一申请只接受最新发起且未被审批提交取代的回查结果。 | **L1 离线验证**，[workbench.test.mjs](../../../web/workbench.test.mjs) |
| 打开项目选择器 | 每个项目显示为链接，链接指向对应项目的默认会话流。 | **L1 离线验证**，[workbench.test.mjs](../../../web/workbench.test.mjs) |
| GET 两个同源入口及允许资源 | 返回各自原文件、统一安全头。额外路径传递给后续处理器，观察资源兼容。 | **L1 离线验证**，[assets_test.go](../../../web/assets_test.go) |

以上入口和 UI **已实施**。**L2 与浏览器真机未验证**。

## 本机受管 CLI

[管理命令测试](../../../local/manage.test.mjs)覆盖 JSON 结构、参数退出码、陈旧 PID、安全日志及 Skill。完整制品验收由[隔离安装套件](../../../tests/integration/cold-start.test.mjs)覆盖。Server 的挑战签名、日志轮转和跨两次重开的任务与审批独立在 Go 层检查。

Stage A 回归覆盖 Server 启动和就绪失败后保留 Daemon 清单、过渡短命令剥离 provider、过渡输出标识，以及 Go 日志跟随与快照的诊断字段和哈希关联字段。离线管理测试使用进程与端口替身，完整回环使用候选二进制。

## GitHub Release 安装

| 前置与入口 | 可观察结果 |
| --- | --- |
| 经标准输入运行 Shell 安装器，清单中有当前平台归档及其他平台归档 | 选择唯一匹配项，校验归档及内部清单，安装可执行入口并输出 PATH 命令。 |
| 下载内容与指定版本的清单摘要不同 | 拒绝安装并清理下载目录。 |
| 传入本地归档和预期 SHA-256 | 保留可选安装根目录和标准输出中的启动器路径。 |
| 远程地址为明文 HTTP 或 file URL | 默认拒绝。测试开关只放行严格匹配的回环 HTTP 地址。 |
| WSL 安装已写入版本目录，启用续装后用同一归档重试 | 校验通过时返回原启动器路径。已安装文件被修改时拒绝续装。 |
| 比对打包脚本、工作流与 Windows 安装入口 | 六个目标、归档格式、清单格式和 URL 路由一致。 |

证据见[安装器测试](../../../tests/integration/install-script.test.mjs)。

## 协作阶段 2A

- Go `TestCollabCompletionChannels` 覆盖两种完成顺序、HTTP 并发、原样重放和终态分歧。Node Outbox 用例覆盖同空间和其他空间继续提交及暂时错误独立退避。
- Go `TestCollabRestartRecoversRunningClaimsWithNewEpoch` 与 Node 代次用例覆盖旧代次证明、旧凭据及原 claim 恢复。HTTP L1 只重启 Go Server，Daemon 保持原 PID 并通过后台轮询对账。
- Go `TestCollabWorkbenchDeliveryReceiptsRetainMessageAndReplyBindings` 与 Node 投递用例覆盖宿主目标、消息关联、steer 不支持、拒绝及不明时回查。
- Go `TestCollabWorkPagesBoundedAndScoped` 与 Node 分页用例覆盖超过 1 MiB 的积压、256 KiB 页上限、分块重组及工作去重。Web 审批用例覆盖过期票据与多种启动状态组合，以及禁止提交决策。

## I. 受管 Codex 与健康检查

| 入口 | 前置条件 | 可观察结果 |
| --- | --- | --- |
| CLI 探测 | 合成版本、缺失程序、无法解析输出或未登录 | 保留 prerelease/build，能力据帮助输出探测，登录结论限定所选隔离目录。 |
| 实例停机 | 私有 IPC 已授权，或 Server 已验证独立停机 HMAC | 优先优雅停机。未授权和响应不明确时不会降级发信号，通道不可达后重新核对归属。 |
| SQLite 诊断 | 正常库与数据页损坏副本 | 只读 `quick_check(1)` 区分正常与业务页损坏，文件字节保持相同。 |
| 真实宿主 L2 | 两份隔离配置登录，终端在线，用户明确批准 Worker | 真实线程与回合证据、Worker 停止与结果、消息回执及关联回复均可核对。 |

入口见[宿主验收](../README.md#阶段-2b-宿主验收)。

## 阶段 2B 终验回归

- `TestCollabRecoveredResultReissuesReportOnlyCredentialAfterRestart` 和本地 Real Host SQLite 恢复用例覆盖晚到摘要与补报确认。
- `TestCollabRestartRecoversRunningClaimsWithNewEpoch` 覆盖普通 Worker 旧会话凭据失效、重签和在途对账。
- 本地 JSON-RPC 拒绝用例覆盖 `failed/host_rejected`。分页中断用例在下一页失败时核对首批回执、水位和重扫去重。
- `TestCollabWorkWatermarkSkipsConsumedSpawnAndKeepsLateApproval` 覆盖跨过旧水位仍可重试的审批和已消费 spawn 的过滤。`TestCollabWorkbenchRedactsRegisteredLongSubpath` 覆盖 11 段凭证。
- 能力探测覆盖 `0.165.0` 下限和较新预发布版。停止态 doctor 用例覆盖仅 Router 登录时报告 Worker 降级。
- 真实 L2 的 `server-only-restart` 分支核对代次、宿主和启动次数，实机结果待独立验收。

## 已有会话自主协作

| 入口 | 预期行为 | 证据 |
| --- | --- | --- |
| 同目录两个逻辑会话加入 | 各有成员凭据、`0600` 绑定和独立收件箱。越权和危险绑定文件被拒绝。 | [Node 协作测试](../../../local/collab.test.mjs) |
| Router 派活、自主认领、提问、答复与汇报 | 通过目录核准后才能认领。认领先持久化。通知按成员代次读取。结果带自报依据，未记录原生停止。 | [Go 生命周期测试](../../../server/collab_cooperative_test.go)，[HTTP L1](../../../tests/integration/http-l1.mjs) |
| 退出、同会话再加入、Server 重启 | 旧代次无法恢复权限。同 claim 的报告可用稳定请求重放。有在途时保持退出中。 | [Go 生命周期测试](../../../server/collab_cooperative_test.go)，[Node 协作测试](../../../local/collab.test.mjs) |
| 工作台列表和详情 | 优先显示会话名，有模式标签和自报说明。公开数据不含登记摘要、成员代次或私密文件值。 | [工作台测试](../../../web/workbench.test.mjs)，[协作契约测试](../../../tests/integration/contract-test.mjs) |
