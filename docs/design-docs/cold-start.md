# 本机冷启动和发布

发行包包含内嵌工作台与观察页的 Go Server、Node CLI 和 Daemon、锁定的生产依赖及协作 Skill。发布脚本接受 `linux/amd64`、`linux/arm64`、`darwin/amd64` 和 `darwin/arm64`。安装器在解包前校验调用者提供的归档 SHA256，随后校验文件清单和目标平台。运行需要 Node 22.5 或更高版本，并须能使用 `node:sqlite`。推荐 Node 24。Linux 停机使用内核 pidfd 安全发信号。

## 命令行为

`connie up` 默认监听 `127.0.0.1:8787`。`--port N` 在成功后保存端口。已有活跃实例使用不同端口、发行版本或运行模式时，先用 `connie stop` 结束该实例。默认后台运行。`--foreground` 等待信号，退出时按 Daemon、Server 的顺序停机。无图形会话或浏览器失败时，地址仍可手工打开。`--no-open` 和 `--json` 跳过浏览器。

`connie status` 检查实例及组件状态。`connie logs --component server|daemon|all --tail N` 查看最近日志，默认 100 行，`--follow` 持续读取。`connie doctor` 检查 Node、制品、目录、SQLite、端口、Agent CLI、Router 登录及 Skill。`connie stop` 保留数据库和凭证。旧角色命令仍由协作 CLI 处理，已有协作登录环境保留原裸 `status` 语义，`daemon status` 明确访问协作控制通道。

管理命令可加 `--json`。非流式输出一个版本化对象。跟随日志逐行输出 JSON。退出码为 0 成功或软降级、1 内部错误、2 参数错误、3 硬依赖或配置错误、4 端口或实例冲突、5 启停或健康故障、6 状态为已停或异常。回环工作台打开即加载项目和审批。CLI 用户凭证从私有的 `CONNIE_HOME/user.json` 取用。

## 私有状态与恢复

默认家目录为 `~/.connie`。目录使用 `0700`，凭证、配置、运行记录和日志使用 `0600`。初始化只生成用户和 Daemon 控制身份。Server 按现有注册格式保存其摘要。Daemon 初始授权目录限于 `data/workspace`，动作限于 `edit`，Router 与 Worker 仍需经过现有绑定和短时签发流程。现有旧版 CLI 登录文件如未关联受管身份，应使用独立的 `CONNIE_HOME` 启动。初次安装的 Daemon 提供受鉴权 IPC 和基础协作控制。真实 Router、Worker 和显性 spawn 宿主依赖受信宿主桥，当前受管引导声明能力不可用。Router 探测使用独立的 `router-home`，默认 Codex 凭证不参与冷启动。

启停操作持有同一 inode 的内核独占锁。关闭操作后释放锁，保留私有空锁文件供后续进程使用。启动时，子进程在父进程写入包含启动身份的清单之前不会接受工作。Server 签署随机健康挑战，CLI 验证签名、配置指纹和 `/healthz` 后才检查已鉴权的 Daemon IPC。发现不兼容实例或外部监听时返回冲突。孤立的进程记录在后续受锁的 `up` 或 `stop` 中清理。已退出或身份不匹配的 PID 不参与停机。Linux 通过 pidfd 发信号，macOS 在发信号前重新核对启动时间、命令摘要和每次启动的随机标识。Server 停机窗口为 10 秒。

Server 和 Daemon 使用独立数据库与日志。管理层用 SQLite 临时库和有界写锁检查做预检。业务表与观察页维持原有实现。受管日志按组件以 1 MiB 为阈值轮转并保留一代，查看时按允许字段输出。

## Skill 停用和移除

已有 Codex、Cursor、Claude 家目录才参与同步。受管目录为对应的 `skills/connie-collab/`。元数据记录模板版本、包版本及文件摘要。用户修改或缺少元数据时默认保留原文件。`--force-skill` 先备份自定义受管文件。`--no-skill-sync` 停用当次同步，已安装文件保留。停机或删除发行版本目录也保留宿主 Skill。需要清除时，先用元数据与当前摘要核对归属，再移除对应受管文件。保留修改文件和备份。
