# 技术设计文档

`docs/technical-design/` 收录基于当前代码实现的系统架构、模块设计与存储规范。`AGENTS.md` 是本目录的阅读入口：

- [architecture.md](architecture.md) 呈现分组件架构图与跨组件核心业务流程图（冷启动、空间唤醒、受控审批启动、受控任务执行、已有会话自主协作、重启对账恢复及 F1 模拟信封链路）。
- [server.md](server.md) 说明协调服务端的受管启动门禁、HTTP 路由分层、`/v1/collab` 与 `/v1/collab/workbench` 状态机与凭据鉴权、F1 任务信封与模拟入口、只读观察页（`/observe/v1`）及飞书回调校验库方法。
- [cli.md](cli.md) 说明单二进制 `connie` 的命令入口与分发模型、标志解析差异、输出格式与退出码、环境变量、角色分流与路由规则、CLI 侧脱敏与制品安全拦截、当前保留的子命令清单，以及隐藏内部诊断与兼容入口边界。
- [daemon.md](daemon.md) 说明本机 `$CONNIE_HOME` 私有文件边界、受管实例启停门禁与诊断实现、Unix Socket 控制通道、Daemon 500 ms 扫描/恢复/投递主循环、自主会话在 Daemon 侧的桥接及 Codex 宿主适配。
- [storage.md](storage.md) 说明两端数据库与本机文件的实体定义、实体关系图、存储选型，以及各实体的字段、存储类型、索引与 JSON 数据结构。
- [decisions.md](decisions.md) 记录当前实现遵循的主要技术决策。

上层文档分类见 [../AGENTS.md](../AGENTS.md)，仓库级开发规范见 [../../AGENTS.md](../../AGENTS.md)。
