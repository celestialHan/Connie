# 代码审查规范

本文是 `docs/engineering/` 的目录入口，写给代码审查 Agent。

每次 CR 必须严格核对以下两点：

1. 本次改动范围符合[目录结构与职责边界](../../AGENTS.md#目录结构与职责边界)规定的目录结构和模块职责。
2. 对照产品交互设计、技术设计和研发规范，确认实现思路符合现有设计和规范。各类文档的阅读入口以根目录的[适用范围与阅读顺序](../../AGENTS.md#适用范围与阅读顺序)为准，不要另编一套索引。

## 具体 CR 规则

本节用于追加已经确认的具体规则。

### Go 参数命名

函数、方法、接口方法、函数类型和函数字面量的参数必须使用能说明用途的名字，接口与实现应对齐。`_` 不算名字，返回值不强制命名。

### 日志规范

服务日志统一通过 [`internal/pkg/slogx`](../../internal/pkg/slogx/log.go) 输出。事件与脱敏约定见[日志说明](../../internal/pkg/slogx/LOGGING.md)。

1. **统一构造、输出与摘要**。Server 和 Daemon 使用 `NewJSONLogger` 构造默认日志器，用 `Emit` 输出结构化事件，用 `AppendID` 生成标识符摘要。Server 可在领域适配中填充关联字段和固定原因码，并保留 `Options.Logger` 注入。业务代码禁止直接使用 `fmt.Print*`、`log.Print*`、裸写 `os.Stderr`、自行构造 JSON 日志处理器或手工拼接标识符哈希与日志 JSON。CLI 帮助、版本、命令结果和错误原因属于用户输出，沿用 CLI 输出接口。
2. **统一受管读写与脱敏**。受管日志写入和轮转走 [`ManagedLog`](../../internal/pkg/slogx/managed.go)，`connie logs` 的读取、跟随和字段过滤走 [`ReadLogs`](../../internal/pkg/slogx/read.go)。禁止旁路直接读写受管日志文件。事件禁止输出原始错误、凭据、本机路径或业务载荷。HTTP 运行时诊断经 [`httpErrorLog`](../../internal/server/server.go) 转为固定事件和原因码。
3. **同步维护约定与测试**。修改事件名、原因码、关联字段或白名单时，在对应的事件入口或共享封装集中修改，同步更新[日志说明](../../internal/pkg/slogx/LOGGING.md)及对应测试，例如 [Server 事件测试](../../internal/server/handler/logging_test.go)或[受管读取测试](../../internal/pkg/slogx/read_test.go)。

### 设计文档同步

如果对核心链路或架构有改动，必须同步更改设计文档。审查 Worker 启动自动批准时，应验证空间隔离、关闭后的新申请门禁，以及 Daemon 票据校验和运行权限。

### 前端焦点描边与 tabindex

审查工作台（`web/`）及同类前端改动时，对照[工作台前端设计](../product-design/ui-design.md)必须检查并标出以下问题：

1. **非交互容器禁止加 `tabindex` 或在点击时出现焦点描边**。不得给布局、滚动等非交互容器或 `div` 添加 `tabindex`（尤其是 `tabindex="0"`），避免将其加入 Tab 序或在鼠标点击时触发容器焦点描边。确实仅用于程序化焦点管理的容器（如 `main[tabindex="-1"]` 或操作后焦点锚点）须保留其焦点恢复职责，同时抑制容器自身的焦点描边。
2. **禁止全局取消 `outline` 破坏键盘可访问性**。不得为了去边框而写全局 `outline: none`、通配去描边或删除全局 `:focus-visible` 规则；按钮、链接、页签、输入框及可键盘操作的自定义控件（如 `role="separator"`）必须继续通过 `:focus-visible` 保留清晰的键盘焦点提示。
