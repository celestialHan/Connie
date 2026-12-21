# 命令行

## 文件与目录

| 位置 | 职责 |
| --- | --- |
| [cli.go](cli.go) | 命令入口、帮助信息和分发 |
| [command.go](command.go) | 定义命令、选项和位置参数，解析并校验命令行语法 |
| [output.go](output.go) | 统一处理文本与 JSON 输出、错误提示和退出码 |
| [collab/](collab/) | 处理登录、审批、会话、消息和任务命令。受管 Router、受控 Worker 和自主 Worker 通过独立的 IPC 入口访问 Daemon，受管会话连接不完整时禁止回退到本机用户身份 |
| [lifecycle/](lifecycle/) | 处理实例和 Daemon 的启停、状态查询、本机诊断及进程管理辅助命令 |
| [logs/](logs/) | 读取本机各组件的日志，支持查看最近记录和持续跟踪 |
| [skill/](skill/) | 展示内置协作指南与参考文档，安装协作 Skill |
| [cli_test.go](cli_test.go) | 验证命令行为、输出和退出码 |
| [command_test.go](command_test.go) | 验证参数解析，检查命令定义与[协作指南](../../skills/collab/SKILL.md)中的示例是否一致 |

## 修改原则

- 依赖身份或会话状态的校验放在业务子包。子包返回结果和错误，流式输出通过回调传递，不反向导入根包。
- 常驻逻辑留在 Server、Daemon 或宿主进程。[运行时管理](../runtime/)维护本机服务的运行状态，[Daemon](../daemon/AGENTS.md) 维护 Agent 会话状态。
- 命令名、参数、JSON 输出和退出码都可能被脚本依赖。修改前检查调用方，语法变更同步更新帮助信息和指南示例。
