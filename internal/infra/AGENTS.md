# 跨端基础设施

此分组只纳入协调服务端与客户端共用的无业务状态基础设施。按职责选择小包。

- [jsonx](jsonx/) 负责通用 JSON 解码与字段校验。协议数字范围、ID、摘要和编码一致性由[共享协议](../protocol/json.go)定义。
- `slogx` 管理 JSON 日志、脱敏、受管轮转与读取白名单。
- [textnorm](textnorm/) 按 Unicode 17 归一化文本。名称参与历史请求匹配，不能在长组合序列中额外插入连接符。展示名规则放在[共享协议](../protocol/display_name.go)。
- `privatefs` 提供私有目录、文件权限、原子写和文件锁。`process` 提供进程身份核验与安全信号。`sqlitecheck` 提供 SQLite 权限检查、只读体检与写探针。

`structure` lint 检查基础包对 CLI、服务端和客户端的反向导入。业务状态机、数据库业务模式和单端专用代码留在各自分组。禁止新增笼统的 `util` 或 `common` 包。
