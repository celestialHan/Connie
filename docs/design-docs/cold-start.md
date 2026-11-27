# 本机冷启动和发布

发行包包含内嵌工作台与观察页的 Go Server、Node CLI 和 Daemon、锁定的生产依赖及协作 Skill。发布目标为 Darwin、Linux 和 Windows 各自的 `amd64` 和 `arm64`。Darwin 和 Linux 包根目录的启动器是 `./connie`，服务端二进制位于 `bin/connie-server`。Windows ZIP 带有 `connie.cmd`，通过默认 WSL 2 发行版运行对应 Linux 包。远程安装器用 GitHub Release 的 `SHA256SUMS.txt` 校验归档，随后验证 Linux 或 Darwin 运行时的文件清单和目标平台。Shell 安装器也接受显式提供的本地归档及 SHA-256。推荐 Node.js 24。远程安装前检查 `node:sqlite` 和 `import.meta.main`。Linux 停机使用内核 pidfd 安全发信号。

## 命令行为

`connie up` 默认监听 `127.0.0.1:8787`。`--port N` 在成功后保存端口。已有活跃实例使用不同端口、发行版本或运行模式时，先用 `connie stop` 结束该实例。默认后台运行。`--foreground` 等待信号，退出时按 Daemon、Server 的顺序停机。无图形会话或浏览器失败时，地址仍可手工打开。`--no-open` 和 `--json` 跳过浏览器。

`connie status` 检查实例及组件状态。`connie logs --component server|daemon|all --tail N` 查看最近日志，默认 100 行，`--follow` 持续读取。`connie doctor` 检查 Node、制品、目录、SQLite、端口、Agent CLI、Router 登录及 Skill。`connie stop` 保留数据库和凭证。旧角色命令仍由协作 CLI 处理，已有协作登录环境保留原裸 `status` 语义，`daemon status` 明确访问协作控制通道。

管理命令可加 `--json`。非流式输出一个版本化对象。跟随日志逐行输出 JSON。退出码为 0 成功或软降级、1 内部错误、2 参数错误、3 硬依赖或配置错误、4 端口或实例冲突、5 启停或健康故障、6 状态为已停或异常。回环工作台打开即加载项目和审批。CLI 用户凭证从私有的 `CONNIE_HOME/user.json` 取用。

## 私有状态与恢复

默认家目录为 `~/.connie`。目录使用 `0700`，凭证、配置、运行记录和日志使用 `0600`。初始化只生成用户和 Daemon 控制身份。Server 按现有注册格式保存其摘要。Daemon 初始授权目录限于 `data/workspace`，动作限于 `edit`，Router 与 Worker 仍需经过现有绑定和短时签发流程。现有旧版 CLI 登录文件如未关联受管身份，应使用独立的 `CONNIE_HOME` 启动。Daemon 通过受鉴权 IPC 提供协作和管理控制。`up` 默认使用真实宿主，显式 `--mock` 使用独立的 Connie 状态目录。Router 与 Worker 分别使用 `router-home` 和 `worker-home`，各自由用户独立通过 Codex 登录。缺少先决条件时保留核心服务并返回对应降级原因。

启停操作持有同一 inode 的内核独占锁。关闭操作后释放锁，保留私有空锁文件供后续进程使用。启动时，子进程在父进程写入包含启动身份的清单之前不会接受工作。Server 签署随机健康挑战，CLI 验证签名、配置指纹和 `/healthz` 后才检查已鉴权的 Daemon IPC。发现不兼容实例或外部监听时返回冲突。孤立的进程记录在后续受锁的 `up` 或 `stop` 中清理。已退出或身份不匹配的 PID 不参与停机。优雅停机先请求 Daemon 私有 IPC 和 Server HMAC 停机控制端。只有控制入口不可达才使用信号。Linux 使用 pidfd。Darwin POSIX 按数值 PID 发信号，回退前核对启动时间、命令摘要和每次启动的随机标识，核对与发信号之间仍有 PID 复用窗口。控制通道的响应不明时返回错误，保留状态供重试。

Server 和 Daemon 使用独立数据库与日志。管理层在临时库验证写入能力，现有业务库使用只读连接与 `PRAGMA quick_check(1)` 检查。有读锁冲突时等待有界。允许读的写保留锁可以与该探针并存。业务表与观察页维持原有实现。受管日志按组件以 1 MiB 为阈值轮转并保留一代，查看时按允许字段输出。

## Skill 停用和移除

已有 Codex、Cursor、Claude 家目录才参与同步。受管目录为对应的 `skills/connie-collab/`。元数据记录模板版本、包版本及文件摘要。用户修改或缺少元数据时默认保留原文件。`--force-skill` 先备份自定义受管文件。`--no-skill-sync` 停用当次同步，已安装文件保留。停机或删除发行版本目录也保留宿主 Skill。需要清除时，先用元数据与当前摘要核对归属，再移除对应受管文件。保留修改文件和备份。


## Go 开发候选

`CGO_ENABLED=0 go build -mod=readonly -o /tmp/connie ./server/cmd/connie` 构建 Go 开发入口。候选提供 `version`、`server [run]` 和读取现有受管文件的 Go `logs`。两个 Server 入口共用启动、管理挑战、日志及网页嵌入路径。

在独立的 `CONNIE_HOME` 测试其他本机命令时，传入 `--daemon-runtime=node --legacy-root /absolute/trusted/package`。该目录须包含同一候选源码中的 `local/`、`skills/` 和已安装的锁定 Node 依赖。过渡管理结果标记 `runtime=node-transition`。受管 Server 由当前 Go 二进制的 `server` 子命令启动，沿用已有的状态文件及 Daemon IPC。SQLite 健康检查通过 Go 驱动执行。Linux 候选的信号回退核对 PID、启动身份、命令摘要和代次。Darwin 候选只通过已鉴权通道停机。

此入口仍处于开发验证。管理与受控协作依赖 Node 过渡路径，cooperative 协议尚待实施。现有发行入口继续使用原有启动方式。

同配置通过 `stop --component server` 停止 Server 后，`up` 会复用通过 IPC 就绪检查的 Daemon。若替换 Server 启动或就绪检查失败，私有实例清单保留 Daemon 的 PID、启动身份和代次，供后续重试或停机使用。
