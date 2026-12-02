# 技术设计文档

`docs/technical-design/` 收录基于当前代码实现的系统架构、模块设计与存储规范。`AGENTS.md` 是本目录的阅读入口：

- [architecture.md](architecture.md) 呈现分组件架构图与跨组件核心业务流程图（冷启动、空间唤醒、PMO 最终回复写回、受控审批启动、受控任务执行、已有会话自主协作、重启对账恢复及 F1 模拟信封链路）。
- [server.md](server.md) 说明协调服务端的模块设计。
- [Worker 收件箱与会话提醒](architecture.md#worker-收件箱与会话提醒) 说明消息投递、权限与恢复。
- [cli.md](cli.md) 说明如何使用 `connie` 命令行，以及命令如何到达本机守护进程或协调服务端。
- [daemon.md](daemon.md) 说明本机守护进程、CLI 与宿主的模块设计。
- [storage.md](storage.md) 说明两端数据库与本机文件的实体定义、实体关系图、存储选型，以及各实体的字段、存储类型、索引与 JSON 数据结构。
- [decisions.md](decisions.md) 记录当前实现遵循的主要技术决策。

上层文档分类见 [../AGENTS.md](../AGENTS.md)，仓库级开发规范见 [../../AGENTS.md](../../AGENTS.md)。
