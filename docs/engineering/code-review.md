# 代码审查规范

本文是 `docs/engineering/` 的目录入口，写给代码审查 Agent。

每次 CR 必须严格核对以下两点：

1. 本次改动范围符合[目录结构与职责边界](../../AGENTS.md#目录结构与职责边界)规定的目录结构和模块职责。
2. 对照产品交互设计、技术设计和研发规范，确认实现思路符合现有设计和规范。各类文档的阅读入口以根目录的[适用范围与阅读顺序](../../AGENTS.md#适用范围与阅读顺序)为准，不要另编一套索引。

## 具体 CR 规则

本节用于追加已经确认的具体规则，目前仅收纳日志调用审查规范。

### 日志规范

日志路径、JSON 结构、标识符摘要、字段白名单与轮转规则统一由代码封装保证，不在本规范重复枚举实现细节；事件与脱敏约定见 [Server 日志说明](../../server/LOGGING.md)。CR 审查时重点核对调用方是否复用现有日志入口：

1. **Server 侧必须复用 `package server` 既有日志方法**：默认 JSON 日志器走 [server.NewJSONLogger](../../server/logging.go)，业务事件与关联标识摘要统一经 `(*Server).log` 与 `logFailure` 输出（Collab 路由统一收口于 [(*collabCall).logRequest](../../server/collab_http.go)），`net/http` 运行时错误统一经 [server/internal/app/server.go](../../server/internal/app/server.go) 的 `httpErrorLog` 适配。禁止在业务代码中直接调用 `fmt.Print*`、`log.Print*`、裸写 `os.Stderr` 或手工拼接标识符哈希与日志 JSON。
2. **受管日志落盘与 CLI 读取必须走既有内部封装**：受管子进程日志文件写入统一复用 [diag.ManagedLog](../../server/internal/diag/managed_log.go)，`connie logs` 读取与字段过滤统一调用 [lifecycle.ReadLogs](../../server/internal/lifecycle/logs.go)，禁止旁路直接读写受管日志文件。Daemon 侧在独立跨包通用日志 package 落地前，仅限使用 [daemon.Run](../../server/internal/daemon/run.go) 挂载在 `diag.ManagedLog` 上的 `*slog.Logger` 记录受控生命周期事件，禁止在子模块散落自建日志器或输出原始错误、凭据、路径与业务载荷。
3. **规范变更收敛进封装代码与单测**：新增或调整日志事件名、原因码、关联字段或白名单时，必须在上述既有日志封装代码中集中修改，并同步更新 [server/logging_test.go](../../server/logging_test.go) 或 [server/internal/lifecycle/logs_test.go](../../server/internal/lifecycle/logs_test.go) 及 [Server 日志说明](../../server/LOGGING.md)。
