# 跨端基础包

此分组只纳入协调服务端与本机端共用的无业务状态基础设施。按职责选择小包。

- `slogx` 管理 JSON 日志、脱敏、受管轮转与读取白名单。
- `wirejson` 提供严格 JSON、字段形态校验和 Spawn 绑定纯哈希。`textnorm` 提供展示名 NFC 归一化和静态码表。
- `privatefs` 提供私有目录、文件权限、原子写和文件锁。`process` 提供进程身份核验与安全信号。`sqlitecheck` 提供 SQLite 权限检查、只读体检与写探针。

禁止反向导入 `internal/cli`、`internal/server`、`internal/local`。业务状态机、数据库业务模式和单端专用代码留在各自分组，包括服务端 `httpx`。禁止新增笼统的 `util` 或 `common` 包。
