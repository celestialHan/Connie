# Connie 代码检查

本地运行 `sh scripts/lint.sh all`，Lint 工作流按检查项分别运行同一脚本。

工具版本锁在 [tools.lock.json](tools.lock.json)。每次 PR 或推到 `main` 运行本页除外链检查以外的各项；外链检查要联网，所以只在每周一或手动时跑。

PR 和推送到 `main` 时，[单测工作流](../workflows/unit-tests.yml)也会运行 `npm test` 和 `npm run test:go`。

## 目录结构

引擎：`scripts/lint/` 里自写的小 Go 程序。规则在 [repository.json](repository.json)。

根目录只允许 `docs/`、`scripts/`、`cmd/`、`internal/`、`skills/`、`tests/`、`web/` 和 `.github/`。根上能放哪些文件也写死了。符号链接不能冒充这些目录或文件。本地缓存和数据库可以存在，但不能被 git 跟踪。

Go 参数命名也由 `scripts/lint/` 检查。函数、方法、接口方法、函数类型和函数字面量的参数必须具名，`_` 不算名字，返回值可匿名。检查直接解析仓库中的 Go 源文件，覆盖测试和带构建标签的文件，跳过 Git 元数据及本地专用目录。

Go 文件长度上限也由 `scripts/lint/` 检查，配置在 [file-limits.json](file-limits.json)。非测试 Go 源文件上限 600 行，`_test.go` 上限 1000 行（按 `wc -l` 换行数统计）；文件头匹配 `^// Code generated .* DO NOT EDIT\.$` 的生成文件自动豁免；契约 JSON、fixture 和文档不受此限。当前 `ratchet` 为空，所有非生成 Go 文件均受默认上限约束。检查器仍支持在 `ratchet` 中登记存量超限文件并执行只降不升的约束：超过登记行数即失败，行数下降时会提示下调或移除条目。

本地：`sh scripts/lint.sh structure`，也是 `sh scripts/lint.sh all` 的第一项。

## Go

引擎：golangci-lint 2.15.0，配置在 [golangci.yml](golangci.yml)。默认规则全关，检查主模块和 `scripts/lint`，只开这些：

- govet：常见可疑写法
- ineffassign、unused：赋值或声明了却不用
- bodyclose：HTTP 响应没关
- nilerr：发现错误却返回空
- nolintlint：`//nolint` 是否写对
- copyloopvar：多余的循环变量拷贝
- funlen：函数长度上限 120 行 / 80 语句（`ignore-comments: true`）；按 `generated: strict` 自动跳过生成文件，豁免 `_test.go`；存量超限函数按 `path + text` 精确登记豁免并启用 `warn-unused: true`
- depguard：限制 handler 和 service 下逐文件导入 DAL，豁免文件见[分层例外台账](server-layering-exceptions.md)
- gofmt：格式

本地：`sh scripts/lint.sh go`

## 协调服务端分层

本地入口为 `sh scripts/lint.sh architecture`，也包含在 `all` 和 PR/main 的 Lint 矩阵中。确认 PATH 上有锁定版本的 go-arch-lint 和 golangci-lint。首次运行前用联网环境填充缓存。

```sh
go mod download
go -C scripts/lint/forbidcalls mod download
sh scripts/lint.sh architecture
```

- [go-arch-lint](server-architecture.yml) 检查当前组件的依赖方向和能识别的注入关系。过渡期组件图允许 handler 和 service 依赖 DAL，文件范围由 depguard 收紧。
- [forbidcalls](forbidcalls.yml) 只分析 handler 和 service 树中的 DAL 符号引用，包含改名 import 和函数取值。独立工具模块把 CLI 固定在 v0.4.0，由脚本按 `-mod=readonly` 构建并使用。优化或迁移代码时同步维护[例外台账](server-layering-exceptions.md)和两份文件白名单。
- `scripts/lint/testdata/layering` 是独立样例模块。脚本先检查工作树，再在临时目录用同一套配置验证接口注入与观察读取，逐项载入 `*.go.fixture` 反例并核对诊断。主模块的 `go test ./...` 不编译反例。

静态检查无法证明每次调用都经过指定接口。同包访问 `Server.db`、调用 `s.transact` 或借助额外接口断言，仍需要代码审查。Go 编译器负责外部包对未导出实现的可见性约束。forbidcalls v0.4.0 的符号遍历覆盖选择器和空白导入，点导入由 depguard 阻断。

## 前端

引擎：Biome 2.6.9，配置在 [biome.json](biome.json)；另有一条 GritQL 规则 [no-raw-html.grit](no-raw-html.grit)。

- 开推荐规则，该用 `const` 的不能用 `var`
- 禁止 `innerHTML`、`outerHTML`、`insertAdjacentHTML`、`document.write` / `writeln`
- 长文件与长函数门禁（均设为 `error`）：JS 文件上限 500 行、JS 函数上限 100 行（`skipBlankLines: true`）；CSS 文件上限 800 行；JS 测试文件（`*.test.mjs` / `*-test.mjs`）文件上限 800 行且关闭函数上限；契约 JSON 不设硬上限
- 观察页三个冻结文件不查，工作台要查

本地：`sh scripts/lint.sh web`

## 文档

引擎：lychee 0.24.2，配置在 [lychee.toml](lychee.toml)。

PR 上离线检查 Markdown 本地链接和锚点，并运行模拟入口相关的 Go 行为测试。外链单独每周一或手动跑：`sh scripts/lint.sh external-links`。

本地：`sh scripts/lint.sh docs`

## 安全和 CI 配置

- gitleaks 8.30.1，配置在 [gitleaks.toml](gitleaks.toml)：扫工作区和提交历史，防止把密钥提交进去。只有一条以前测试用的假密钥在 [gitleaks.ignore](gitleaks.ignore) 里放过。
- actionlint 1.7.12：检查 `.github/workflows/` 里的配置。

本地：`sh scripts/lint.sh security-workflow`

要改规则或白名单，编辑对应配置后跑同一条命令即可。
