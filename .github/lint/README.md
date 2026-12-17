# Connie 代码检查

本地运行 `sh scripts/lint.sh all`，Lint 工作流按检查项分别运行同一脚本。

工具版本锁在 [tools.lock.json](tools.lock.json)。每次 PR 或推到 `main` 跑前五项；外链检查要联网，所以只在每周一或手动时跑。

PR 和推送到 `main` 时，[测试工作流](../workflows/unit-tests.yml)分别报告 `web-unit-test`、`local-unit-test`、`server-unit-test` 和 `integration-test`。对应的本地命令是 `npm test`、`npm run test:go:local`、`npm run test:go:server` 和 `npm run test:integration`。Go 测试启用竞态检测。集成项依次运行 Connie 黑盒生命周期、Daemon 与 Server 协作、安装器三组测试，并分别保留各组的运行日志。

## 目录结构

引擎：`scripts/lint/` 里自写的小 Go 程序。规则在 [repository.json](repository.json)。

根目录只允许 `docs/`、`scripts/`、`cmd/`、`internal/`、`skills/`、`tests/`、`web/` 和 `.github/`。根上能放哪些文件也写死了。符号链接不能冒充这些目录或文件。本地缓存和数据库可以存在，但不能被 git 跟踪。

Go 参数命名也由 `scripts/lint/` 检查。函数、方法、接口方法、函数类型和函数字面量的参数必须具名，`_` 不算名字，返回值可匿名。检查直接解析仓库中的 Go 源文件，覆盖测试和带构建标签的文件，跳过 Git 元数据及本地专用目录。

[导入检查](../../scripts/lint/import_boundaries.go)解析 `internal/` 下所有 Go 文件的直接导入，包括测试和带构建标签的文件。跨端禁令、`dal` 反向导入 `service` 或 `handler`、`service` 反向导入 `handler` 均无例外。

`handler` 和 `service` 直接导入 `dal`、`database/sql`、`modernc.org/sqlite` 或其子包时，只有[存量清单](import-boundaries.json)中的文件可通过。改用接口后，文件不再穿层或已删除时须同步移除条目。清单按路径只减不增，不能替换。默认对比 `HEAD`，可用 `CONNIE_LINT_BASE=main sh scripts/lint.sh structure` 检查分支上已提交的改动。CI 对比 PR 目标提交或推送前的提交。基线尚无清单时，逐项核实基线源码已有对应穿层导入。

Go 文件长度上限也由 `scripts/lint/` 检查，配置在 [file-limits.json](file-limits.json)。非测试 Go 源文件上限 600 行，`_test.go` 上限 1000 行（按 `wc -l` 换行数统计）；文件头匹配 `^// Code generated .* DO NOT EDIT\.$` 的生成文件自动豁免；契约 JSON、fixture 和文档不受此限。当前 `ratchet` 为空，所有非生成 Go 文件均受默认上限约束。检查器仍支持在 `ratchet` 中登记存量超限文件并执行只降不升的约束：超过登记行数即失败，行数下降时会提示下调或移除条目。

本地：`sh scripts/lint.sh structure`，也是 `sh scripts/lint.sh all` 的第一项。

## Go

引擎：golangci-lint 2.15.0，配置在 [golangci.yml](golangci.yml)。默认规则全关，检查主模块和 `scripts/lint`，只开这些：

- govet：常见可疑写法
- ineffassign、unused：赋值或声明了却不用
- bodyclose：HTTP 响应没关
- nilerr：发现错误却返回空
- nolintlint：`//nolint` 是否写对
- forbidigo：禁止业务代码使用 `fmt.Print*`、`log.Print*`、内置 `print` / `println` 和 `os.Stderr`，按类型识别导入别名。豁免 `internal/cli/`、`scripts/lint/` 和 `_test.go`。`internal/pkg/slogx/log.go` 仅豁免 `os.Stderr`，供默认日志器使用。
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
- 观察页三个冻结文件不查，工作台要查

本地：`sh scripts/lint.sh web`。工作台的程序化焦点锚点统一使用 `[tabindex="-1"]:focus` 抑制描边，由 `npm test` 中的[焦点测试](../../web/workbench/message-delivery.test.mjs)检查。

在临时副本中分别还原以下写法，运行 `sh scripts/lint.sh web` 和 `node --test --test-isolation=none --test-name-pattern='createAPI defaults|member rail drag removes' web/workbench.test.mjs`，可复现两类回归。

| 临时改动 | Biome 报错 | 测试报错 |
| --- | --- | --- |
| `api.js` 中将默认参数改为 `fetcher = globalThis.fetch` | `Call the browser method on its owner or bind it to that owner.` | `fetch requires the browser global receiver` |
| `appearance.js` 中改为 `globalThis.removeEventListener?.(type, listener.bind(null))` | `Reuse the registered listener. Binding again creates a different function.` | `pointerup removes the registered pointermove listener` |

## 文档

引擎：lychee 0.24.2，配置在 [lychee.toml](lychee.toml)。

PR 上离线检查 Markdown 本地链接和锚点，并运行模拟入口相关的 Go 行为测试。外链单独每周一或手动跑：`sh scripts/lint.sh external-links`。

本地：`sh scripts/lint.sh docs`

## 安全和 CI 配置

- gitleaks 8.30.1 扫描工作区和提交历史，配置在 [gitleaks.toml](gitleaks.toml)。已核实的历史误报按提交、路径、规则和行号记录在 [gitleaks.ignore](gitleaks.ignore)，不豁免后续变更。
- actionlint 1.7.12：检查 `.github/workflows/` 里的配置。

本地：`sh scripts/lint.sh security-workflow`

要改规则或白名单，编辑对应配置后跑同一条命令即可。
