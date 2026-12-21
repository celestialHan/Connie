# Daemon 开发指南

## 模块边界

- [Engine](engine/) 组装服务、管理生命周期。[Dispatcher](dispatcher/) 按请求来源分发，Agent 事件统一交给 Inbox。
- [Inbox](inbox/service.go) 先持久化事件，再交给 [Team](team/service.go) 选择收件人、调度会话。Inbox 按调度结果投递并记录回执。
- Team 管理成员、角色授权、执行恢复和 Worker 结算。[Runtime](runtime/service.go) 负责本机 Agent 探测和原生会话操作。新增 Agent 适配放在 Runtime，角色策略留在 Team。
- [Prompt](prompt/) 集中维护角色指令和投递提示。成员变更由 Server 下发脱敏后的结构化数据，Daemon 在投递时生成 Router 提示。
- [Outbox](outbox/service.go) 负责可靠发送，Router 最终回复与执行事件、投递回执分队列发送。确认落库后由 Team 决定是否继续执行或结算。
- [Auth](auth/) 按已登记的执行续期，禁止扫描项目寻找续期对象。[Store](store/) 独占本地数据库，[Model](model/) 只放跨包共享的数据结构。

## 修改时必须守住的约束

- **调用与授权**　跨包调用 Team、Runtime、Inbox 和 Outbox 走各自的 `Service`。远端请求和 Agent 命令不能借用本机管理权限。受管会话按当前回合授权，自主 Worker 按当前绑定授权。发现会话不授予控制权。
- **会话互斥**　投递、绑定变更、凭据续期和结算共用 Team 的会话锁。身份核验与操作须在同一次加锁内完成。普通提醒只在会话空闲时投递。
- **启动与恢复**　首份完整快照通过身份校验后，才启动后台发送、续期和结算。只有完整快照能证明认领缺失。Server 普通重启保留凭据，协作数据库状态版本变化时先等待在途操作结束，再清除旧凭据。
- **持久化与重试**　状态变更和对应的待发回执须在同一事务内落库。队列为空不能证明发送成功。启动或投递结果不明时，先核实原执行，禁止盲目重放。

跨包集成测试和共享样例放在 [daemontest](daemontest/)。涉及权限或故障恢复时，参阅[安全设计](../../docs/security.md)和[可靠性设计](../../docs/reliability.md)。
