# 协调服务端分层例外台账

PR 1 登记的基线为 `6ce6bc881b64939e46979efda52827b8ec80c62d`。下表路径相对于 `internal/server/`，依赖列中的 `dal` 和 `dal/mock` 同样位于该目录。所有条目的负责人均为「待 Tony 指定」。

[depguard](golangci.yml) 和 [forbidcalls](forbidcalls.yml) 按文件批准下表的 DAL 依赖。仅符号引用的条目只在 forbidcalls 登记。符号列记录当前用途。修改已批准文件时仍须审查新增调用，及时删除已退出的文件豁免。

## DAL 文件例外

| 文件 | 依赖及符号 | 原因 | 阶段与退出条件 |
| --- | --- | --- | --- |
| `handler/boundaries_test.go` | `dal/mock` · `Artifact`、`Artifacts`、`Artifacts.Dir`、`Artifacts.OpenVerified`、`Artifacts.Stage` | 现有 Handler 测试装配或持久化断言 | 对应域迁移后改用契约替身或把存储断言移到集成测试 |
| `handler/collab_http.go` | `dal` · `CommitRejected`、`MessageAttachments.Stage`、`MessageAttachments.Remove`、`MessageAttachments.OpenVerified` | 根据事务提交失败原因决定是否保留附件 | 第 4 阶段协作事务策略迁入 service 后删除 |
| `handler/collab_hub_test.go` | `dal` · `CollabSave`、`Workers` | 现有 Handler 测试装配或持久化断言 | 对应域迁移后改用契约替身或把存储断言移到集成测试 |
| `handler/collab_im.go` | `dal` · `CollabObject`、`IMBindingActive` | IM 绑定检查和消息请求解码仍直接依赖 DAL | 第 3 阶段 IM 迁入 service 后删除 |
| `handler/collab_messages_test.go` | `dal` · `CollabObject` | 现有 Handler 测试装配或持久化断言 | 对应域迁移后改用契约替身或把存储断言移到集成测试 |
| `handler/collab_project_test.go` | `dal` · `CollabGet`、`CollabObject`、`CollabSave`、`Spaces` | 现有 Handler 测试装配或持久化断言 | 对应域迁移后改用契约替身或把存储断言移到集成测试 |
| `handler/collab_test.go` | `dal` · `CollabObject` | 现有 Handler 测试装配或持久化断言 | 对应域迁移后改用契约替身或把存储断言移到集成测试 |
| `handler/collab_workbench_test.go` | `dal` · `CollabGet`、`CollabObject`、`CollabSave`、`Spaces`、`Spawns` | 现有 Handler 测试装配或持久化断言 | 对应域迁移后改用契约替身或把存储断言移到集成测试 |
| `handler/observer_read.go` | `dal` · `BeginObservation`、`ObservationIDs`、`ObservationRows`、`ObservationState` | 冻结观察域的只读事务与快照查询 | 观察域迁移获批并通过回归后删除 |
| `handler/server_test.go` | `dal` · `MessageAttachments.Dir`（仅符号引用） | 健康检查测试模拟附件目录不可写 | 第 2 阶段健康接口化并移除测试对该字段的访问后删除 |
| `handler/store.go` | `dal` · `Initialize`、`MessageAttachments`、`Open`、`ProbeWritable`、`Transact`；`dal/mock` · `Artifacts`、`MessageAttachments.Dir` | 打开并初始化存储、事务与探针装配，含 mock 制品适配器 | 第 2 阶段装配迁至 wiring 后删除旧文件豁免 |
| `service/collab.go` | `dal` · `CollabGet`、`CollabObject`、`CollabRecord`、`NormalizeSpaceRecord`、`ReplayRequest`、`SaveRequest`、`Spaces`、`Spawns`、`Tasks`、`Workers` | 协作服务直接引用 DAL 持久化或请求辅助符号 | 第 4 阶段该域迁到 ports/storage 后删除 |
| `service/collab_store.go` | `dal` · `AppendEvent` | 协作服务直接引用 DAL 持久化或请求辅助符号 | 第 4 阶段该域迁到 ports/storage 后删除 |
| `service/collab_user.go` | `dal` · `MatchingIssuedTokens` | 协作服务直接引用 DAL 持久化或请求辅助符号 | 第 4 阶段该域迁到 ports/storage 后删除 |
| `service/im/feishu.go` | `dal` · `ConsumeFeishuNonce` | IM 服务直接查询或写入 DAL | 第 3 阶段该域迁到 ports/storage 后删除 |
| `service/im/project.go` | `dal` · `CollabGet`、`CollabObject`、`DeleteIMBinding`、`IMBindings`、`IMChatInUse`、`IMLookupBinding`、`IMProjectBinding`、`SaveIMBinding`、`Spaces`、`IMBinding`、`Owner` | IM 服务直接查询或写入 DAL | 第 3 阶段该域迁到 ports/storage 后删除 |
| `service/member/collab.go` | `dal` · `ActiveDaemonSpaces`、`Claims`、`CollabGet`、`CollabObject`、`CollabSave`、`ControlledAttachProof`、`Daemons`、`EventData`、`HasWorkerClaim`、`LastEventSequence`、`Spaces`、`Spawns`、`StoppedEvent`、`Tasks`、`Tokens`、`Workers` | 协作服务直接引用 DAL 持久化或请求辅助符号 | 第 4 阶段该域迁到 ports/storage 后删除 |
| `service/member/collab_cooperative.go` | `dal` · `CollabGet`、`CollabSave`、`HasRetainedRegistration`、`RegistrationHistory`、`RetainRegistration`、`Tasks`、`Workers` | 协作服务直接引用 DAL 持久化或请求辅助符号 | 第 4 阶段该域迁到 ports/storage 后删除 |
| `service/member/collab_membership.go` | `dal` · `ActiveSessionCount`、`CollabGet`、`CollabSave`、`Daemons`、`InFlightWorkerTasks`、`UnsettledWorkerTasks`、`Workers` | 协作服务直接引用 DAL 持久化或请求辅助符号 | 第 4 阶段该域迁到 ports/storage 后删除 |
| `service/member/collab_spawn.go` | `dal` · `Claims`、`CollabGet`、`CollabSave`、`FindInboxStream`、`Inbox`、`PendingApprovals`、`Spaces`、`Spawns`、`Workers` | 协作服务直接引用 DAL 持久化或请求辅助符号 | 第 4 阶段该域迁到 ports/storage 后删除 |
| `service/member/collab_user.go` | `dal` · `CancelUnclaimedControlledWorkerTasks`、`CollabGet`、`CollabSave`、`HasUnsettledSpawns`、`ProjectedWorkers`、`RejectUnstartedWorkerSpawns`、`Workers` | 协作服务直接引用 DAL 持久化或请求辅助符号 | 第 4 阶段该域迁到 ports/storage 后删除 |
| `service/member/collab_work.go` | `dal` · `Claims`、`CollabGet`、`CollabObject`、`HasRevokedWorkerTask`、`Spaces`、`Spawns`、`WorkCandidates`、`WorkClaims`、`WorkDelivery`、`WorkWaterline` | 协作服务直接引用 DAL 持久化或请求辅助符号 | 第 4 阶段该域迁到 ports/storage 后删除 |
| `service/mock/artifact.go` | `dal/mock` · `LoadArtifact`、`Artifacts.OpenVerified`、`Artifacts.Stage`、`Artifacts.Publish`、`Artifacts.Remove` | mock 存储实现依赖 | 第 5 阶段 mock 迁到 ports/storage 后删除 |
| `service/mock/task.go` | `dal/mock` · `CreateManifest`、`CreateTask`、`LoadArtifact`、`LoadTask`、`SaveTask`、`TaskExists`、`TaskRows`、`Artifacts.PublishSeed`、`Artifacts.OpenVerified` | mock 存储实现依赖 | 第 5 阶段 mock 迁到 ports/storage 后删除 |
| `service/space/collab.go` | `dal` · `AttachedWorkerCount`、`Claims`、`CollabList`、`CollabSave`、`CompleteRouterWakeClaims`、`HasRouterWake`、`HasUnresolvedTasks`、`LatestRouterClaim`、`RouterSettlementCounts`、`SpaceEvents`、`SpaceSettlementCounts`、`Spaces`、`TaskResults`、`Tasks`、`VisibleWorkers` | 协作服务直接引用 DAL 持久化或请求辅助符号 | 第 4 阶段该域迁到 ports/storage 后删除 |
| `service/space/collab_inbox.go` | `dal` · `Claims`、`CollabGet`、`CollabObject`、`FindInboxItem`、`FindInboxStream`、`Inbox`、`InboxPage`、`Tasks`、`Workers`、`Epoch`、`Router`、`Task`、`Worker` | 协作服务直接引用 DAL 持久化或请求辅助符号 | 第 4 阶段该域迁到 ports/storage 后删除 |
| `service/space/collab_user.go` | `dal` · `Claims`、`CollabGet`、`CollabList`、`CollabObject`、`CollabRecord`、`CollabSave`、`CompleteSpaceClaims`、`DeleteIMBinding`、`DeliveryReceiptSource`、`DetachSpaceWorkers`、`FirstTaskResult`、`HasEvent`、`HasFirstEvent`、`HasUnsettledSpawns`、`MessageSpace`、`NoticeSource`、`RejectSpaceSpawns`、`Spaces`、`Tasks`、`UserSpaceLog`、`UserSpaces`、`Workers` | 协作服务直接引用 DAL 持久化或请求辅助符号 | 第 4 阶段该域迁到 ports/storage 后删除 |
| `service/space/conversation_quote.go` | `dal` · `CollabGet`、`CollabObject`、`ConversationQuoteSource`、`Tasks` | 协作服务直接引用 DAL 持久化或请求辅助符号 | 第 4 阶段该域迁到 ports/storage 后删除 |
| `service/space/message_images.go` | `dal` · `InsertMessageAttachment`、`ReadMessageAttachment` | 协作服务直接引用 DAL 持久化或请求辅助符号 | 第 4 阶段该域迁到 ports/storage 后删除 |
| `service/task/collab.go` | `dal` · `ArtifactMetadata`、`ArtifactPublished`、`ArtifactTotals`、`CollabGet`、`CollabObject`、`CollabSave`、`CreateCollabArtifact`、`Daemons`、`LastEventSequence`、`PublishCollabArtifact`、`ResultEvent`、`RouterSettlementCounts`、`Spaces`、`Tasks`、`Workers` | 协作服务直接引用 DAL 持久化或请求辅助符号 | 第 4 阶段该域迁到 ports/storage 后删除 |
| `service/task/collab_cooperative.go` | `dal` · `Claims`、`CollabGet`、`CollabSave`、`CooperativeQueue`、`Tasks` | 协作服务直接引用 DAL 持久化或请求辅助符号 | 第 4 阶段该域迁到 ports/storage 后删除 |
| `service/task/collab_user.go` | `dal` · `SpaceArtifacts` | 协作服务直接引用 DAL 持久化或请求辅助符号 | 第 4 阶段该域迁到 ports/storage 后删除 |

## 组件及基础设施例外

| 文件或包 | 依赖及符号 | 原因 | 阶段与退出条件 |
| --- | --- | --- | --- |
| `handler/http.go` | `Server.db.PingContext`、`s.probeStorage` | `/healthz` 存储可用性检查 | 第 2 阶段健康接口化后经 `ports/runtime` 探测 |
| `handler/collab_hub.go` | Gorilla WebSocket 的 `Upgrade`、连接表、Ping/Pong、关闭 | 传输职责留在 handler | 传输例外持续有效。连接生命周期迁出后撤销相应依赖 |
| `handler/im/feishuim/store.go` | SQLite 驱动注册、`sql.Open` | Feishu 运行时适配器的本机数据库 | 第 2 阶段审查装配归属，迁出后收紧驱动依赖 |
| `dal/sqlite.go` | `dal/mock.Initialize` | 当前存储初始化涵盖 mock | 第 5 阶段 mock 收口时复核初始化边界 |
| `handler/collab_http.go` | `workbenchRouterApproval`、`workbenchSessions` | 工作台在本机用户完成入口鉴权后通过注入的回调访问本机 | 第 4 阶段迁到出站接口后移除旧回调字段 |

其他同包文件仍能调用 `s.transact` 或访问 `Server.db`。文件级规则也无法检查同包类型断言或额外接口断言带来的调用。审查时须确认正式业务未借用存量观察、装配和探针能力。第 2 阶段开始将装配迁至 `wiring`，引入 `ports/api`、`ports/storage` 和 `ports/runtime`。后续逐域移除业务 handler 的数据库字段及辅助函数，并用包边界和未导出实现类型封闭剩余路径。外包直接引用未导出类型会被 Go 编译器拒绝。
