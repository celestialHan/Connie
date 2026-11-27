# Lint 维护指南

在仓库根目录运行 `sh scripts/lint.sh all`，依次执行下表的五项检查。PR 和推送到 `main` 时，[Lint 工作流](../workflows/lint.yml)将这五项作为独立任务运行。`external-links` 单独联网运行，CI 在每周一 03:17 UTC 或手动触发工作流时执行这一项。

| 检查项 | 检查内容和配置 | 本地命令 |
| --- | --- | --- |
| `structure` | 仓库文件和目录白名单，[repository.json](repository.json) | `sh scripts/lint.sh structure` |
| `go` | 两个 Go 模块的代码检查和格式，[golangci.yml](golangci.yml) | `sh scripts/lint.sh go` |
| `web` | JS、CSS、JSON 和原始 HTML 写入，[biome.json](biome.json)、[no-raw-html.grit](no-raw-html.grit) | `sh scripts/lint.sh web` |
| `docs-contracts` | Markdown 离线链接、Schema JSON 语法和契约测试，[lychee.toml](lychee.toml)、[lint.sh](../../scripts/lint.sh) | `sh scripts/lint.sh docs-contracts` |
| `security-workflow` | 工作区和 Git 历史中的凭据、GitHub Actions 工作流，[gitleaks.toml](gitleaks.toml)、[gitleaks.ignore](gitleaks.ignore)、[lint.sh](../../scripts/lint.sh)中的 actionlint 命令 | `sh scripts/lint.sh security-workflow` |
| `external-links` | Markdown 联网链接检查，[lychee.toml](lychee.toml) | `sh scripts/lint.sh external-links` |

本地入口从 `PATH` 读取工具，并核对各工具的版本。脚本设置 `GOTOOLCHAIN=local` 和 `GOPROXY=off`，运行前需备齐本机 Go 工具链和依赖缓存。版本与资产记录见 [tools.lock.json](tools.lock.json)。

## 目录与文件

- 仓库顶层允许七个业务目录 `contracts/`、`docs/`、`scripts/`、`server/`、`skills/`、`tests/`、`web/`，以及 `.github/`。根目录允许的常规文件是 `.dockerignore`、`.gitignore`、`AGENTS.md`、`Dockerfile`、`README.md`、`compose.yaml`、`config.example.json`、`go.mod`、`go.sum`、`package-lock.json`、`package.json`。`.git` 另行允许为目录或常规文件，以兼容 Git worktree。
- 受管范围包括 `.github/` 及其 `lint/`、`workflows/`，`contracts/` 及其 `collab-v1/`，`docs/` 及其 `design-docs/`，以及 `tests/` 下的 `integration/`、`fixtures/`、`fixtures/contracts/` 和 `fixtures/observer/`。每个受管目录的直接子项按白名单核对。
- `local_ignored_dirs` 允许根目录存在本地配置、依赖、缓存和产物目录。Git 索引检查禁止跟踪名单中的路径或其子项，包括显式列出的 `server/.gocache/`。
- `local_ignored_files` 按文件名模式允许根目录存在本地常规文件，例如 `mock.json`、SQLite 数据库及其伴随文件、`*.tmp`。Git 索引检查禁止跟踪根目录中匹配这些模式的文件。
- 结构检查用 `Lstat` 核对条目类型。根目录和受管目录要求白名单条目是真实目录或常规文件，符号链接不可替代它们。用于本地豁免的根目录条目也须符合相应类型。

## Go 代码

`golangci-lint` 对主模块和 `scripts/lint` 模块分别执行 `run ./...`，共享一份配置。配置关闭默认 linter 集，只启用下列检查，并用 `gofmt` 检查 Go 源码格式。

| linter | 检查内容 |
| --- | --- |
| `govet` | 可疑的 Go 写法，例如格式化调用的参数类型不匹配 |
| `ineffassign` | 赋值后从未读取该值的情况 |
| `unused` | 未使用的声明 |
| `bodyclose` | HTTP 响应体是否关闭 |
| `nilerr` | 检查到错误后却返回 `nil` 的情况 |
| `nolintlint` | `//nolint` 指令的用法和有效性 |
| `copyloopvar` | 冗余的循环变量复制 |

## JS、CSS 和 JSON

Biome 在仓库范围内检查 `.js`、`.mjs`、`.css` 和 `.json`，依据配置跳过本地配置、依赖、缓存和产物目录。格式化和 Assist 已关闭。检查沿用锁定版本的默认推荐规则，额外显式将 `style/useConst` 和 `suspicious/noVar` 设为错误，分别要求未重新赋值的绑定使用 `const`，以及禁止 `var`。脚本仅报告错误级及以上的诊断。

`no-raw-html.grit` 匹配 JavaScript 语法节点，以下写法会报错：

- 给 `.innerHTML`、`.outerHTML` 或以对应字符串字面量作键的方括号属性赋值。
- 调用 `element.insertAdjacentHTML(...)` 或 `element["insertAdjacentHTML"](...)`。
- 调用 `document.write(...)`、`document.writeln(...)`、`window.document.write(...)` 或 `window.document.writeln(...)`。

注释和普通字符串只包含文字，读取 `element.innerHTML` 是属性访问，给 `textContent` 赋值使用的是另一种属性名，因此均不匹配上述语法模式。动态内容用 DOM 节点和 `textContent` 渲染。

只读观察页 `/observe/` 是冻结面，配置显式豁免 [web/index.html](../../web/index.html)、[web/app.js](../../web/app.js) 和 [web/app.css](../../web/app.css)，避免 lint 驱动对冻结资产的修改。工作台仍按上述规则检查。

## 文档与契约

Lychee 从仓库根目录扫描 Markdown，包含隐藏目录中的 Markdown，并排除 `.git`、`.agents`、`.aws` 和 `.codex` 路径。配置排除私有地址，并将片段检查设为 `anchor-only`。`docs-contracts` 使用 `--offline` 检查本地链接和锚点。`external-links` 复用同一配置并允许访问外部链接。

`docs-contracts` 将 `contracts/` 下所有 `*.schema.json` 交给 `JSON.parse` 检查语法。随后运行 [Node 契约测试](../../tests/integration/contract-test.mjs)检查 Schema 引用、样例和哈希向量，并通过[测试用规范化哈希实现](../../tests/integration/canonical-hash.mjs)计算摘要，再运行 `./server` 的 `TestFrozenHashVectors`、`TestFrozenMessageShapes`、`TestStrictRawJSON` 与 `TestFixtureAuthorizationAndGate`，覆盖服务端的哈希、消息结构、严格 JSON 解析与授权门禁。

## 安全与工作流

- Gitleaks 使用默认规则扫描当前工作区（`dir`）和本地 Git 所有引用可达的提交历史（`git --log-opts=--all`）。CI 为此获取完整历史。两次扫描均启用 `--redact=100`，在输出中遮盖发现的凭据。目录扫描配置排除 Git 元数据及指定的依赖和缓存目录。
- `gitleaks.ignore` 仅豁免一条历史误报。该指纹对应历史冷启动测试中用于验证脱敏的样例，按提交、路径、规则和行号定位。
- actionlint 检查 `.github/workflows/*.yml`，包括 lint 和 release 工作流，校验工作流结构、表达式和任务引用等。
- 工具锁文件记录版本、发布标签及 Linux amd64 资产的文件名、下载 URL 和 SHA-256。[CI 安装脚本](../../scripts/lint/install-tools.sh)通过 HTTPS 下载并在解包或安装前校验 SHA-256。`lint.sh` 在运行时比对 `PATH` 中工具的 `--version` 输出与锁定版本。

## 扩展与维护

1. **Go 规则**。在 `golangci.yml` 的 `linters.enable` 中添加规则，有参数时在同一文件中设置，再运行 `sh scripts/lint.sh go` 检查两个模块。
2. **Biome 内置规则**。在 `biome.json` 的 `linter.rules` 对应分组中设置规则和级别。需要让 CI 阻断的规则设为 `error`，然后运行 `sh scripts/lint.sh web`。
3. **GritQL 规则**。在 `.github/lint/` 添加 `.grit` 文件，通过 `biome.json` 的 `plugins` 注册，并更新 `repository.json` 的文件白名单。验证应拦截的语法和应通过的读取、注释及字符串示例，再运行 `structure` 与 `web`。
4. **目录白名单**。编辑 `repository.json` 中对应目录的 `dirs` 或 `files`，按现有顺序插入。需要检查新目录的内容时，同时添加对应的 `managed` 项。运行 `sh scripts/lint.sh structure` 验证。
5. **工具版本**。在 `tools.lock.json` 同步更新版本、发布标签、资产文件名、URL、SHA-256 和需要的归档内可执行文件名。核对发布资产和摘要，用新版本运行受影响的分项，再运行 `sh scripts/lint.sh all`。升级 Lychee 时也运行 `sh scripts/lint.sh external-links` 验证联网路径。
