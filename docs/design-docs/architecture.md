# Go 服务与 Node 执行端各自持久化

## 任务跨 HTTP 边界流转

Go 服务提供任务 HTTP 接口，保存任务和制品记录。Node 守护进程轮询派发，持久接收任务，再调用适配器。受控 stdio 宿主承载原生交互。执行端用状态和结果信封回报证据。服务端确认任务的连续事件水位，执行端依据该水位重放原事件。[仓库说明](../../README.md)给出组件现状。[F1 模拟传输](../../TRANSPORT.md)规定轮询、确认和模拟写回。[F1 协议](../../CONTRACT-NOTES.md)规定业务语义。[任务信封模式](../../contracts/v1.schema.json)定义版本 1 的消息结构。

观察界面走独立的同源只读接口。可信宿主启用观察策略后，观察读取受生产范围约束。当前可执行文件未启用观察策略。生产观察来源和生产飞书链路未接通。模拟写回只记录配置的结果。参见[页面说明](../../web/README.md)、[服务端观察说明](../../server/OBSERVER.md)和[观察契约](../../contracts/observer-v1.md)。

## 两端的初始化入口说明存储边界

| 存储 | 当前可直接核对的事实 |
| --- | --- |
| Go | [服务端初始化](../../server/store.go)的 `initialize` 在事务中创建 `feishu_nonce`、`agent`、`task` 和 `artifact`，随后调用 `migrateObserverSource`。[`server/sqlite.go`](../../server/sqlite.go)仅作为驱动导入依据。[模块文件](../../go.mod)列出 `modernc.org/sqlite`。 |
| Node | [本地存储](../../local/store.mjs)的 `Store` 构造函数通过 `DatabaseSync` 打开独立数据库，初始化 `LocalExecution`、`NativeBinding` 和 `NativeFact`。Node 侧使用 `node:sqlite`，运行前提见[仓库说明](../../README.md)。 |

独立存储设计由两端各管提交。跨端恢复依赖证据、持久化幂等键和连续确认水位。观察迁移的文档行为见[服务端观察说明](../../server/OBSERVER.md)。本次只读到 Go 初始化中的迁移调用，迁移函数体及其余业务实现未审阅。未启动数据库，未验证迁移、容量或运行时行为。

接口、数据流、持久化边界或生产接入状态变化时，维护者按[变更同步表](../DEVELOPMENT.md#按变更同步文档)更新本页和对应来源。
