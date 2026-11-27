# Connie 冷启动执行记录

基线 `5881f76bbe83abbd62a425e7ce310080494aa381`。已实施受管 CLI、Server 健康签名、Daemon 基础协作引导、离线构建与安装脚本、薄 Skill 及测试。完整制品与独立验收待办。

## 验证结果

| 精确命令 | 结果 |
| --- | --- |
| `node --test --test-isolation=none local/manage.test.mjs` | 六项通过。运行时仓库 `bin/connie-server` 放入同次构建的 Server，陈旧 PID 测试覆盖两次 stop 和清单清理。 |
| `node --test --test-isolation=none tests/integration/contract-test.mjs local/collab.test.mjs local/collab-cli.test.mjs local/app-server-adapter.test.mjs` | 56 项通过。 |
| `npm test` | 56 项通过，两个测试文件因缺少 `pino` 无法加载。 |
| `npm run test:go` | Server 与 Server 入口包的 race 测试通过。新增挑战签名、轮转以及任务和审批跨两次重开的断言通过。 |
| `GOPROXY=off GOTOOLCHAIN=local GOCACHE=/tmp/connie-gocache go test -mod=readonly ./web` | 通过。 |
| `node --test --test-isolation=none web/workbench.test.mjs` | 九项通过。 |
| `CONNIE_TEST_LOOPBACK=1 npm run test:l1:http` | 回环监听探测退出 1，`listen EPERM: operation not permitted 127.0.0.1`。 |
| `node --test --test-isolation=none tests/integration/cold-start.test.mjs` | 收集十项测试，因缺少已安装制品目录全部跳过。 |
| `GOPROXY=off GOTOOLCHAIN=local GOCACHE=/tmp/connie-gocache npm_config_cache=/tmp/connie-npm-cache scripts/build-release.sh linux/amd64 0.1.0-rc.1 /tmp/connie-releases` | 退出 1。离线 npm 缓存缺少 `thread-stream@4.2.1`，归档和 SHA256 清单均未生成。 |
| `GOPROXY=off GOTOOLCHAIN=local GOCACHE=/tmp/connie-gocache CGO_ENABLED=0 go build -mod=readonly -trimpath -buildvcs=false -o /tmp/connie-server-linux-amd64 ./server/cmd/connie-server` | 通过。ELF x86-64 静态链接。SHA256 `f8e826accfbef0799562da528c001b1ec599d2c317eac5be80ed611bdbe48011`。 |
| `GOPROXY=off GOTOOLCHAIN=local GOCACHE=/tmp/connie-gocache GOOS=linux GOARCH=arm64 CGO_ENABLED=0 go build -mod=readonly -trimpath -buildvcs=false -o /tmp/connie-server-linux-arm64 ./server/cmd/connie-server` | 通过。ELF AArch64 静态链接。SHA256 `9f2d348f657ddc7aec09609fc981e30b25169c679d335ce96142becfa3a29da6`。 |
| `GOPROXY=off GOTOOLCHAIN=local GOCACHE=/tmp/connie-gocache GOOS=darwin GOARCH=arm64 CGO_ENABLED=0 go build -mod=readonly -trimpath -buildvcs=false -o /tmp/connie-server-darwin-arm64 ./server/cmd/connie-server` | 退出 1。缺少 `github.com/mattn/go-isatty` 和 `github.com/ncruces/go-strftime` 的 `go.sum` 条目。 |
| `GOPROXY=off GOTOOLCHAIN=local GOCACHE=/tmp/connie-gocache GOOS=darwin GOARCH=amd64 CGO_ENABLED=0 go build -mod=readonly -trimpath -buildvcs=false -o /tmp/connie-server-darwin-amd64 ./server/cmd/connie-server` | 同样在只读 Go 校验阶段退出 1。 |
| `git diff --check` 与 `git diff --exit-code HEAD -- web server/observer.go server/observer_read.go go.mod go.sum package-lock.json` | 通过。 |

待在允许回环 TCP 与 Unix socket 的宿主提供完整锁定依赖，构建并安装归档，再以 `CONNIE_RELEASE_DIR` 指向版本目录运行隔离套件。真机浏览器、真实 Agent、Skill 在任意更新步骤强制中断，以及宿主文件访问追踪待核。当前 Skill 的原子文件替换带可恢复的过渡元数据，两份文件之间仍有短暂的过渡状态。

文档同步包括仓库中英用法、产品、架构、决策、日志、存储、恢复、测试入口及技术债。业务 HTTP 契约、业务表、观察交互与迁移规则沿用现有定义，相关契约文档及历史归档不适用。独立验收与归档由维护者确认。
