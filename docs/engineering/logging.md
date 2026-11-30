# 日志规范

日志用于定位请求、队列、存储和执行阶段的问题。授权、执行终态及 ACK 以持久记录为准。日志写入失败（包括 EPIPE）只影响诊断，不能改变业务事务或执行结果，也不能重新触发任务。传输结果不明时，按原幂等键补报同一持久操作。见[协作恢复](../technical-design/architecture.md#协作恢复)。

## 关键路径的出入口要有日志

关键路径开始时记录操作和阶段，结束时记录结果。启动、授权和派发、执行与回报、制品传输都应能从日志找到处理到哪一步。现行例子包括 `server.starting`、`sqlite.ready`、`http.listening`、`dispatch.accepted`、`status.accepted`、`result.accepted` 和 `artifact_upload.accepted`。SQLite 成功日志须等相应阶段成功后再写。模拟的 `reply.sent` 对应已保存的模拟回执。自主登记、目录核准、认领、收件和报告由协作请求日志记录操作类别、状态及关联摘要。

两端使用 `time`、`level`、`component`、`event` 等基础字段，按事件补充允许的状态、证据类型或计数。Server 业务日志使用 `component=server`，默认 JSON 的 `msg` 与事件名相同。新增调用时检查字段和值。日志禁止写入请求或响应正文、原始 URL 和请求头、原始错误、凭据及签名材料、卡片和任务指令、文件字节、本机路径、内容或制品摘要，以及成员名称、登记密钥及其摘要、会话绑定文件正文与 Worker 凭据。

两端使用原标识的同一串 UTF-8 字节计算六个关联键，分别为 `task_id_hash`、`message_id_hash`、`executor_id_hash`、`agent_id_hash`、`threadId_hash`、`turnId_hash`。值为 `"sha256:" + lowercase_hex(SHA256(raw_UTF8_bytes))`，不去掉空白、不改大小写、不做 Unicode 归一化。缺失、空值、非法 Unicode 或超过 1024 UTF-8 字节时省略对应键。`event_seq` 只记录正安全整数。排查时先按 `task_id_hash` 找同一任务，再按 `message_id_hash` 和 `event_seq` 核对发送与 ACK。关联摘要仅供诊断，不能作为匿名化或授权依据。见[Go 日志实现](../../server/logging.go)与[任务协议](../technical-design/architecture.md#信封保留业务身份和执行目标)。

## 异常路径要有日志

拒绝、失败和结果未决时记录发生阶段及固定原因码，适用时附数字 `http_status`。例如请求拒绝可记录 `unauthorized` 或 `hash_conflict`，SQLite 事务失败记录 `begin`、`commit` 或 `rollback`，制品校验失败记录 `artifact_hash_mismatch`。INFO 用于里程碑，WARN 用于拒绝、可恢复失败或未决状态，ERROR 用于服务或操作失败。观察接口使用独立事件。Daemon 的出站确认与退避另存于本地事务记录。见[Server 日志说明](../../server/LOGGING.md)。

真实宿主探测在诊断结果中保留探测路径、可解析版本、固定状态和原因。日志仍遵循本机路径限制。原生 stderr 单独排空，子进程原始 stderr 不进入 Connie 日志。终端输出仅供当前用户查看，投递和执行证据保存在本地协作库。

## 日志要存到固定路径

- **受管实例**使用 `$CONNIE_HOME/logs/server.log` 和 `$CONNIE_HOME/logs/daemon.log`。两份文件均为私有日志，权限为 `0600`，以 1 MiB 为大小阈值轮转并保留一代。见[受管实例实现](../../server/internal/lifecycle/instance.go)与[Daemon 启动实现](../../server/internal/daemon/run.go)。
- **独立 Server**默认由 `log/slog` 向 stderr 写单行 JSON。部署时由宿主或服务管理器收集到固定位置，负责轮转、保留期限、磁盘配额和访问控制。重定向到文件时同样由宿主管理轮转。终端输出无法替代持久审计。可通过 `Options.Logger` 注入 logger，输出策略由注入方负责。现行实现没有定制 EPIPE 处理、背压、日志健康计数或退出排空，默认 Handler 写入错误不会通过 slog 返回业务层。见[进程接线](../../server/internal/app/server.go)与[配置入口](../../server/store.go)。
- **Compose** 静态声明 `json-file`、`max-size: "10m"` 和 `max-file: "3"`，运行尚未验证。非受管本机运行没有仓库内采集配置，当前也没有远程日志出口。见[Compose 配置](../../compose.yaml)。

使用 `connie logs --component server|daemon|all --tail N` 查看最近日志，默认 100 行。加 `--follow` 持续读取，可用 `--json` 输出。快照和文本跟随使用同一诊断字段集，只展示有值且通过校验的时间、级别、组件、事件、操作、阶段、结果、原因、耗时及关联字段。可展示的关联字段限 `task_id_hash`、`message_id_hash` 和正安全整数 `event_seq`。见[运行说明](../technical-design/architecture.md#go-单二进制运行说明)。
