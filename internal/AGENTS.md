# internal 模块边界

Connie 用同一个可执行文件启动 Server 和 Daemon，两者可以独立部署和重启。跨模块改动先看[系统架构](../docs/architecture.md)，再按职责阅读模块指南。

- [CLI](cli/AGENTS.md) 负责命令交互和进程入口组装。Server 和 Daemon 不依赖 CLI，工作台请求由两端直接处理。
- [运行时管理](runtime/) 负责本机一套 Server 和 Daemon 的初始化、配对、启停与巡检。启停时须核对进程身份，前台命令退出时只能回收本次启动的进程。
- [Daemon](daemon/AGENTS.md) 通过 [team](daemon/team/) 管理本机成员、调度和角色执行，通过 [daemon/runtime](daemon/runtime/) 对接本机 Agent，按设备配对授权提供本机能力。
- [Server](server/AGENTS.md) 负责工作台登录、项目授权与协作状态。Server 与 Daemon 通过协议协作，生产代码禁止相互导入或共用数据库。仅 [daemontest](daemon/daemontest/) 的 `*_test.go` 可导入 `server` 启动集成测试服务。
- [共享协议](protocol/) 统一客户端与 Server 必须一致的编码、名称校验和 Worker 审批绑定规则。[devicerpc](protocol/devicerpc/) 定义设备配对、请求与响应的加密格式。连接生命周期和审批决策由两端各自管理。
- [基础设施](infra/AGENTS.md) 只放跨端复用的无业务状态能力。单端专用逻辑留在所属模块。
- Daemon 负责维护 [Agent 指令](daemon/prompt/)，按需查阅的协作指南放在 [skills/collab](../skills/collab/)。权限和消息路由由代码判定。

## 客户端共享模块

Server 与以下模块禁止相互导入。通信包通过回调交付请求，不能反向依赖 Daemon。

- [ipc](ipc/) 持有私有 Unix Socket 协议和监听实现。Daemon 监听，CLI 和实例管理作为客户端。
- [serverapi](serverapi/) 封装与 Connie Server 的 HTTP 和 WebSocket 通信，使用共享设备协议建立加密通道并管理连接。制品上传统一在这里检查文件身份和凭证路径。
- [identity](identity/) 管理 `$CONNIE_HOME/config/identity.json` 及 ID 生成。
