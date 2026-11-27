# Connie

## 产品介绍 / Product overview

Connie 是面向开发者和运维人员的本地 Codex 协同工具。Router 负责派发任务，Worker 在本机执行。你可以在 Web 工作台审批新的 Worker 启动申请，跟踪任务进度并查看执行结果。

Connie coordinates local Codex sessions for developers and operators. The Router delegates tasks to Workers that run on your machine. The web workbench lets you approve Worker launches, track progress, and review results.

## 安装 / Install

运行需要支持 `node:sqlite` 的 Node.js（推荐 Node.js 24）。使用真实 Worker 时，还需要支持所需能力的 Codex CLI（`0.165.0` 或更高版本）。从源码打包还需要 Go `1.26.0` 或兼容的更新版本。

Connie requires Node.js with `node:sqlite` support. Node.js 24 is recommended. Real Workers also require Codex CLI `0.165.0` or later with the required capabilities. Building from source also requires Go `1.26.0` or a compatible newer version.

上面的 Node.js 要求适用于现有发行包。Stage B 源码候选可用 `CGO_ENABLED=0 go build -mod=readonly -trimpath -o /tmp/connie ./server/cmd/connie` 构建。该候选的 `connie up` 用同一 Go 二进制启动两个进程，真实宿主依赖独立登录的 Codex 配置。详情和验收边界见 [Stage B 运行说明](docs/design-docs/go-stage-b.md)。

The Node.js requirement above applies to the existing release package. Build the Stage B candidate with `CGO_ENABLED=0 go build -mod=readonly -trimpath -o /tmp/connie ./server/cmd/connie`. Its `connie up` starts two processes from the same Go executable. Real hosting requires independently authenticated Codex profiles. See the [Stage B runtime notes](docs/design-docs/go-stage-b.md).

### 构建安装包 / Build a package

在仓库根目录执行以下命令，以 Apple Silicon Mac 为例。其他打包目标为 `darwin/amd64`、`linux/arm64` 和 `linux/amd64`。前两条命令准备离线构建所需的依赖缓存。

Run these commands from the repository root. The example targets Apple Silicon Macs. Other build targets are `darwin/amd64`, `linux/arm64`, and `linux/amd64`. The first two commands populate the caches used by the offline build.

```sh
npm ci --ignore-scripts
go mod download
scripts/build-release.sh darwin/arm64 dev ./tmp/releases
```

### 安装并启动 / Install and start

已有安装包时，从这一步开始。下面用随包提供的 `.sha256` 文件读取预期校验值。

If you already have a package, start here. The example reads the expected checksum from the accompanying `.sha256` file.

```sh
archive=./tmp/releases/connie-dev-darwin-arm64.tar.gz
sha256=$(awk 'NR == 1 {print $1}' "$archive.sha256")
connie_bin=$(scripts/install.sh "$archive" "$sha256")
export PATH="$(dirname "$connie_bin"):$PATH"
export CONNIE_HOME="${CONNIE_HOME:-$HOME/.connie}"
connie up
```

默认工作台地址是 http://127.0.0.1:8787/workbench/。首次启动会创建独立的 Router 和 Worker 配置。要启用真实 Codex 执行，分别登录这两份配置，然后重启 Connie。

The default workbench URL is http://127.0.0.1:8787/workbench/. The first start creates separate Router and Worker profiles. To enable real Codex execution, sign in to both profiles and restart Connie.

```sh
HOME="$CONNIE_HOME/router-home" CODEX_HOME="$CONNIE_HOME/router-home" codex login
HOME="$CONNIE_HOME/worker-home" CODEX_HOME="$CONNIE_HOME/worker-home" codex login
connie stop
connie up
```
