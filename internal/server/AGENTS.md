# 协调服务端

[Server 入口](server.go) 负责配置、依赖组装和 HTTP 服务启停。`handler.API` 只接收 HTTP 请求需要的能力，服务的创建和关闭由 `Server` 负责。[Chi 路由](handler/routes.go)统一注册，只有监听端口的 Server 开放进程管理与工作台会话入口并挂载静态资源。进程内复用仅开放协作路由，不能关停服务。进程管理辅助命令归 [CLI](../cli/lifecycle/)。

- [协作路由](handler/routes.go) 在 Chi 中声明路径、角色和业务 Handler，工作台与其他调用方共用的操作只在 `registerShared` 声明。HTTP 模板用 `{name}`，持久化命令和幂等键沿用 `:name`。[令牌权限](service/member/request.go) 由 Service 按角色和绑定范围显式授予，新增接口不自动授予 Agent 权限。
- Handler 根包负责[访问检查和请求日志](handler/api.go)。路由完成访问检查后，向[业务 Handler](handler/request/request.go) 显式传入请求数据、鉴权信息和服务依赖。通用的 [HTTP 解析与响应](handler/request/http.go) 放在 request 包。业务 Handler 负责参数和成功状态码，解码错误交由 Service 在鉴权后返回。子包按请求用途划分，消息、收件箱和图片归 `message`，项目生命周期归 `space`，成员和本机会话接入归 `member`，命令审批与 Worker 创建授权归 `approval`。跨模块集成测试与共享测试环境放在 [servertest](servertest/)。
- [WebSocket](handler/websocket.go) 只处理协议升级、心跳和帧读写。接入鉴权和协议协商归 [member](handler/member/connection.go)，[push](service/push/) 在事务提交后推送事件，并管理设备请求。设备请求只在原连接上有效，重连时不重发。
- [Service](service/coordination/service.go) 统一管理请求鉴权和事务。权限检查与业务写入在同一事务内完成，提交后再推送事件、调用设备或读取脱敏所需的数据。[DAL](dal/sqlite.go) 负责存储初始化、健康检查和持久化。严格遵循 `Handler → Service → DAL`，Handler 不接触数据库。`service/` 根目录只放模块目录，各模块在 `service.go` 定义对外接口，包外仅通过构造函数取得接口并调用。
- `service/auth` 管理工作台登录与会话。[浏览器会话](handler/auth/session.go) 和 [Agent 配置](handler/agent/device.go) 共用工作台入口，设备离线不影响登录态。设备请求只发给配对的 Daemon，不转发登录凭据，不在数据库事务内等待设备响应。
- 项目 IM 的渠道注册及存储路径由 [handler/im](handler/im/providers.go) 管理，项目规则在 `service/im`，绑定读写在 `dal`。接入步骤见 [README](../../README.md#飞书-router--feishu-router)。
- `model` 共享实体与信封数据结构。业务子包按需声明接口，避免反向依赖 Handler 根包。Connie 消息使用[共享协议](../protocol/json.go)的严格解码规则。飞书回调使用 [jsonx](../infra/jsonx/) 解码，保留第三方数字格式。
- `dal` 独占 `server.db` 和存放 `attachment-*` 文件的聊天附件目录。修改时保持协作协议和受控成员的权限边界。
