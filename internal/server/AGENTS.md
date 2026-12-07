# 协调服务端

根包负责 `connie server` 的配置校验、监听、静态页挂载、受控启动与优雅关闭。协作空间中的 Router（PMO 智能体）属于业务领域。

- `handler` 集中分发 HTTP 路径，负责入口鉴权和编解码。`service` 负责业务规则和状态机，`dal` 隐藏 SQL 和制品持久化。层间用接口隔离。正式业务的接入与服务按 `space`、`member`、`task`、`im` 分包。
- 项目 IM 的渠道注册在 Server 启动入口，项目规则在 `service/im`，绑定读写在 `dal`。渠道适配器位于 `handler/im`。见 [IM 流程](../../docs/technical-design/architecture.md#im-流程)。
- `handler/mock`、`service/mock`、`dal/mock` 各自承接测试和契约领域对应层。仅在 `mock=true` 时成组挂载 `/fixture/*`、`/v1/poll`、`/v1/events` 与 `/v1/artifacts`，与 `/v1/collab` 分开注册。实现编进产品二进制，测试消息样例放在 [tests/fixtures/messages.json](../../tests/fixtures/messages.json)。
- `model` 共享实体与信封数据结构。`httpx` 提供服务端专用的响应错误、请求头和路径校验，保留在此分组。
- `dal` 独占 `server.db` 、F1 的 `blob-*` 目录和存放 `attachment-*` 文件的聊天附件目录。禁止导入 `internal/local/...`。修改时保持协作协议、受控成员门禁和冻结观察接口的现有行为。

协调服务端的现行分层约束和过渡例外见[分层例外台账](../../.github/lint/server-layering-exceptions.md)。从仓库根目录运行 `sh scripts/lint.sh architecture` 验证组件依赖、文件级规则和正反样例。
