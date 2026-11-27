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
- 现行。[产品设计](../PRODUCT_DESIGN.md)说明产品定位、形态与设计原则。工作台与观察页细节见[工作台前端设计](web-ui.md)、[页面说明](../../web/README.md)与[服务端观察说明](../../server/OBSERVER.md)。
- 现行。[仓库开发指南](../../AGENTS.md)说明阅读入口、评审规则、变更同步与检查命令。脚本以 [package.json](../../package.json) 为据。跨组件集成测试与共享样例见 [tests/](../../tests/)；Go 与模块内单测就近放在对应源码目录。

文档新增、移动、职责或状态变化时，维护者更新本页。

- [本机冷启动和发布](cold-start.md)记录受管实例、离线制品、命令和状态边界。

- [已有会话自主协作](protocol.md#已有会话自主协作)定义成员模式、代次、认领及自报依据。

- [Stage B Go 候选运行说明](go-stage-b.md)覆盖本机生命周期、协作认证、恢复和验收边界。
