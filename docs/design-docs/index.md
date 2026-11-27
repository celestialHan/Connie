# 按改动范围阅读设计

- 现行。[架构](architecture.md)说明两端职责、任务关系和主流程。两机部署为设计，待核。
- 受管真实 Codex 宿主已接入，模型闭环待 L2。[Router 与本地协同](router-local-collab.md)说明后台隐身 Router、前台显性 Worker、角色化 CLI 与 Token 硬隔离、新建 Worker 的人工确认门禁，以及需 Tony 拍板的残留边界。
- 现行。[存储](storage.md)对照两端表、索引、迁移和制品目录。迁移与容量未验证。
- 现行。[协议](protocol.md)记录 HTTP、证据与 ACK。实际 app-server 协议待核。
- [F1 公共协议](contract-notes.md)定义信封、哈希与消费语义。[F1 模拟 HTTP 传输](transport.md)定义请求、回执和模拟边界。
- 现行。[恢复](recovery.md)记录授权、取消、重开与重放边界。生产故障恢复未验证。
- 现行。[日志](logging.md)记录字段、跨端关联、缓冲和退出责任。异步管道故障与轮转待核。
- 历史。[设计来源沿革](source-map.md)标明各版本的保留、替代与未落地内容。
- 现行。[决策约束](decisions.md)说明幂等、未知执行、取消和来源隔离。依据见 [F1 协议](contract-notes.md)与[服务端观察说明](../../server/OBSERVER.md)。运行行为待核。
- 历史。[按段落使用 F1 材料](decisions.md#按段落使用-f1-材料)标出草稿启动和验证措辞。依据见 [F1 模拟传输](transport.md)与 [F1 协议](contract-notes.md)。契约与实现的逐项对齐待核。
- 现行。[观察页设计](../DESIGN.md)说明入口、来源状态和交互。依据见[页面说明](../../web/README.md)与[服务端观察说明](../../server/OBSERVER.md)。生产运行待核。
- 现行。[产品目标与现状](../PRODUCT_SENSE.md)说明授权至结果写回的设计。模拟路径和生产断点以[仓库说明](../../README.md)为据。
- 现行。[开发规则](../DEVELOPMENT.md)说明评审和同步。阅读入口见[任务入口](../../AGENTS.md)，脚本以 [package.json](../../package.json) 为据。
- 已归档。[文档实施计划](../exec-plans/completed/context-system-20261124.md)记录实施范围、基线和独立静态验收结果。
- 现行。[技术债记录](../exec-plans/tech-debt-tracker.md)记录欠项和复核时机。来源见[仓库说明](../../README.md)、[仓库脚本](../../package.json)和上列 F1 材料。

- 现行。[质量规范](../testing/README.md)和[组件接口用例](../testing/interface-cases/cases.md)记录检查要求、接口断言和证据边界。依据见[仓库脚本](../../package.json)、[Go 模块](../../go.mod)、[开发规则](../DEVELOPMENT.md)及用例所引的测试。执行待核，本轮未执行。

文档新增、移动、职责或状态变化时，维护者更新本页。

- [本机冷启动和发布](cold-start.md)记录受管实例、离线制品、命令和状态边界。

- [已有会话自主协作](protocol.md#已有会话自主协作)定义成员模式、代次、认领及自报依据，[实施记录](../exec-plans/connie-attach-existing-session-20261127.md)记录验证范围。
