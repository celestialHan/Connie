# Connie 代码检查

本地运行 `sh scripts/lint.sh all`，Lint 工作流按检查项分别运行同一脚本。

工具版本锁在 [tools.lock.json](tools.lock.json)。每次 PR 或推到 `main` 跑前五项；外链检查要联网，所以只在每周一或手动时跑。

PR 和推送到 `main` 时，[测试工作流](../workflows/unit-tests.yml)分别报告 `web-unit-test`、`local-unit-test`、`server-unit-test` 和 `integration-test`。对应的本地命令是 `npm test`、`npm run test:go:local`、`npm run test:go:server` 和 `npm run test:integration`。Go 测试启用竞态检测。集成项分别运行 Go 集成测试和安装器测试。

## 目录结构

引擎：`scripts/lint/` 里自写的小 Go 程序。规则在 [repository.json](repository.json)。

根目录只允许 `docs/`、`scripts/`、`cmd/`、`internal/`、`skills/`、`web/` 和 `.github/`。根目录文件也受白名单限制，禁止用符号链接替代。`.idea/`、本地缓存和数据库可以存在，但不能被 Git 跟踪。

Go 参数命名也由 `scripts/lint/` 检查。函数、方法、接口方法、函数类型和函数字面量的参数必须具名，`_` 不算名字，返回值可匿名。检查直接解析仓库中的 Go 源文件，覆盖测试和带构建标签的文件，跳过 Git 元数据及本地专用目录。

[导入检查](../../scripts/lint/import_boundaries.go)解析 `internal/` 下所有 Go 文件的直接导入，包括测试和带构建标签的文件。Server 与客户端模块（`daemon`、`identity`、`ipc`、`serverapi`）禁止互相导入，双方都不能依赖 CLI 或 `internal/runtime`。跨端导入仅允许 `internal/daemon/daemontest` 目录下的 `*_test.go` 引用 `internal/server`。通信包 `ipc` 和 `serverapi` 不能依赖 `daemon`。CLI 通过 IPC 操作本地会话，不能直接导入 `daemon/store` 或 `daemon/team`。`daemon/runtime` 不得依赖角色服务、项目模型、IPC 或角色指令，只有 `daemon/runtime` 内部可以直接导入 Agent 适配器。`internal/runtime` 不能依赖 CLI 或 Server，`infra` 不能依赖上述模块或 `protocol`。服务端禁止 dal 导入 service 或 handler，也禁止 service 导入 handler。`handler/api.go` 不得导入 service 包。

[Runtime 边界检查](../../scripts/lint/runtime_boundary.go) 要求业务方通过 `runtime.Local()` 返回的 `Service` 操作本机 Agent。根包只在 `service.go` 公开这个接口与入口函数。公开类型仅允许 `Selection.Allows` 直接判断配置，会话和提醒目标不公开操作方法。包外不能导入 Runtime 子包。

[Team 边界检查](../../scripts/lint/team_boundary.go) 要求 Team 根包在 `service.go` 中声明公开接口，`team.New` 返回 `Service` 接口。禁止通过别名或函数暴露具体的 `service` 类型。外部只能导入 Team 根包，子包不能反向依赖根包。根包仅在 `service.go` 的角色工厂中使用 `router.New(...)` 和 `worker.New(...)`，直接返回包内的 `role` 和 `workerRole` 接口。别名导入和测试文件同样受检查。

`handler` 通过 `service` 访问 `dal`，禁止直接导入 `dal`。前两层均禁止直接导入 `database/sql`、`modernc.org/sqlite` 及其子包。[Service 边界检查](../../scripts/lint/server_boundary.go)要求各模块在自己的 `service.go` 中定义对外接口和构造函数，具体实现保持包内可见。

Go 文件长度上限也由 `scripts/lint/` 检查，配置在 [file-limits.json](file-limits.json)。非测试 Go 源文件上限 600 行，`_test.go` 上限 1000 行（按 `wc -l` 换行数统计）；文件头匹配 `^// Code generated .* DO NOT EDIT\.$` 的生成文件自动豁免；契约 JSON、fixture 和文档不受此限。当前 `ratchet` 为空，所有非生成 Go 文件均受默认上限约束。检查器仍支持在 `ratchet` 中登记存量超限文件并执行只降不升的约束：超过登记行数即失败，行数下降时会提示下调或移除条目。

本地：`sh scripts/lint.sh structure`，也是 `sh scripts/lint.sh all` 的第一项。

## Go

引擎：golangci-lint 2.15.0，配置在 [golangci.yml](golangci.yml)。默认规则全关，检查主模块和 `scripts/lint`，只开这些：

- govet：常见可疑写法
- ineffassign、unused：赋值或声明了却不用
- bodyclose：HTTP 响应没关
- nilerr：发现错误却返回空
- nolintlint：`//nolint` 是否写对
- forbidigo：业务代码通过 `slogx.NewJSONLogger` 构造日志器，通过 `slogx.Emit` 或领域适配器输出事件。禁止直接构造标准库 slog 日志器、直接调用 log 或 slog 输出方法，以及使用 `fmt.Print*`、内置 `print` / `println` 和 `os.Stderr`。豁免 CLI 根包的 `cli.go` 和 `output.go`、Lint 工具和测试文件。`internal/infra/slogx/log.go` 可构造默认日志器并输出事件。日志字段脱敏仍需结合业务语义审查。
- copyloopvar：多余的循环变量拷贝
- funlen：函数长度上限 120 行 / 80 语句（`ignore-comments: true`）；按 `generated: strict` 自动跳过生成文件，豁免 `_test.go`；存量超限函数按路径、函数名和完整告警数值匹配，保留 `warn-unused: true`
- gofmt：格式

funlen 同时超出两项时只报告语句数。因此 `structure` 还会按 [function_limits.go](../../scripts/lint/function_limits.go) 登记的上限检查从 `func` 到闭合大括号的物理行数（含首尾、空行和注释）。这与 funlen 忽略注释的行数口径不同。两项检查均不允许增长。函数缩短时同步调低登记值，告警数值下降时更新精确匹配。函数删除或恢复到默认限制内时，移除两处登记。评审时检查登记值只降不升。

本地：`sh scripts/lint.sh structure` 和 `sh scripts/lint.sh go`

## 前端

引擎：Biome 2.6.9，配置在 [biome.json](biome.json)；GritQL 规则见 [no-raw-html.grit](no-raw-html.grit) 和 [browser-methods.grit](browser-methods.grit)。

- 开推荐规则，该用 `const` 的不能用 `var`
- 禁止 `innerHTML`、`outerHTML`、`insertAdjacentHTML`、`document.write` / `writeln`
- 传递 `globalThis` / `window` 上的 `fetch`、计时器、媒体查询等方法时，绑定原对象或用闭包调用。注销监听器时复用注册时的函数引用。静态规则检查列出的方法名和点号访问，不追踪别名或解构。
- 长文件与长函数门禁（均设为 `error`）：JS 文件上限 500 行、JS 函数上限 100 行（`skipBlankLines: true`）；CSS 文件上限 800 行；JS 测试文件（`*.test.mjs` / `*-test.mjs`）文件上限 800 行且关闭函数上限；契约 JSON 不设硬上限

`web/workbench/marked.js` 是原样引入的 marked 15.0.12 生成文件，不适用项目的源码格式和长度规则；其许可证随工作台资源发布。升级时须同步替换上游发布文件、许可证并验证渲染行为。

本地：`sh scripts/lint.sh web`。[焦点测试](../../web/workbench/message-delivery.test.mjs)和 [Worker 会话测试](../../web/workbench/worker-conversation.test.mjs)随 `npm test` 运行，检查 Tab 顺序、焦点恢复和键盘焦点样式。

在临时副本中分别还原以下写法，运行 `sh scripts/lint.sh web` 和 `node --test --test-isolation=none --test-name-pattern='createAPI defaults|member rail drag removes' web/workbench.test.mjs`，可复现两类回归。

| 临时改动 | Biome 报错 | 测试报错 |
| --- | --- | --- |
| `api.js` 中将默认参数改为 `fetcher = globalThis.fetch` | `Call the browser method on its owner or bind it to that owner.` | `fetch requires the browser global receiver` |
| `appearance.js` 中改为 `globalThis.removeEventListener?.(type, listener.bind(null))` | `Reuse the registered listener. Binding again creates a different function.` | `pointerup removes the registered pointermove listener` |

## 文档

引擎：lychee 0.24.2，配置在 [lychee.toml](lychee.toml)。

PR 上离线检查 Markdown 本地链接和锚点，并运行 JSON 解码、路由、协作权限和重启恢复相关的 Go 行为测试。外链单独每周一或手动跑：`sh scripts/lint.sh external-links`。

本地：`sh scripts/lint.sh docs`

## 安全和 CI 配置

- gitleaks 8.30.1 扫描工作区和提交历史，配置在 [gitleaks.toml](gitleaks.toml)。已核实的历史误报按提交、路径、规则和行号记录在 [gitleaks.ignore](gitleaks.ignore)，不豁免后续变更。
- actionlint 1.7.12：检查 `.github/workflows/` 里的配置。

本地：`sh scripts/lint.sh security-workflow`

要改规则或白名单，编辑对应配置后跑同一条命令即可。
