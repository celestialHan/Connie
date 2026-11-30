# 代码审查规范

本文是 `docs/engineering/` 的目录入口，写给代码审查 Agent。

每次 CR 必须严格核对以下两点：

1. 本次改动范围符合[目录结构与职责边界](../../AGENTS.md#目录结构与职责边界)规定的目录结构和模块职责。
2. 对照产品交互设计、技术设计和研发规范，确认实现思路符合现有设计和规范。各类文档的阅读入口以根目录的[适用范围与阅读顺序](../../AGENTS.md#适用范围与阅读顺序)为准，不要另编一套索引。

## 具体 CR 规则

本节用于追加已经确认的具体规则，目前仅收纳现有日志规范。

### 日志规范

#### 日志位置

- 受管实例使用固定路径 `$CONNIE_HOME/logs/server.log` 和 `$CONNIE_HOME/logs/daemon.log`，便于排查。独立 Server 默认向 stderr 写单行 JSON，由宿主收集到固定位置。
- `connie logs --component server|daemon|all --tail N` 按组件查看最近日志，默认 100 行，支持 `--follow` 和 `--json`。只展示通过校验的允许字段。关联字段限 `task_id_hash`、`message_id_hash` 和 `event_seq`。

#### 日志格式

- 关键路径记录入口阶段和出口结果，如 `server.starting` 和 `dispatch.accepted`。拒绝、失败和结果未决时记录阶段和固定原因码，如 `unauthorized`，适用时附数字 `http_status`。基础字段为 `time`、`level`、`component`、`event`。Server 默认 JSON 的 `msg` 与事件名相同。详见 [Server 日志说明](../../server/LOGGING.md)。
- 两端用原标识的 UTF-8 字节计算 `task_id_hash`、`message_id_hash`、`executor_id_hash`、`agent_id_hash`、`threadId_hash`、`turnId_hash`，格式为 `"sha256:" + lowercase_hex(SHA256(raw_UTF8_bytes))`，不裁剪空白、不改大小写、不做 Unicode 归一化。缺失、空值、非法 Unicode 或超过 1024 UTF-8 字节时省略对应键。`event_seq` 只记录正安全整数。关联摘要仅供诊断，不作匿名化或授权依据。
- 禁止写入请求或响应正文、原始 URL、请求头、原始错误、子进程原始 stderr、凭据及签名材料、卡片和任务指令、文件字节、本机路径、内容或制品摘要、成员名称、登记密钥及其摘要、会话绑定文件正文和 Worker 凭据。

#### 日志存储

- 受管日志文件权限为 `0600`，以 1 MiB 为阈值轮转并保留一代。独立 Server 由宿主管理轮转、保留期限、磁盘配额和访问控制。[Compose 配置](../../compose.yaml)静态声明 `json-file`、`max-size: "10m"` 和 `max-file: "3"`，运行尚未验证。
- 授权、执行终态和 ACK 以持久记录为准。日志写入失败不得改变业务事务或执行结果，也不得重新触发任务。传输结果不明时按原幂等键补报。见[协作恢复](../technical-design/architecture.md#跨端重启与状态对账恢复流程)。
