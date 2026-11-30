# 主要技术决策

本页只记录当前源码实现中已经落地并持续生效的主要技术决策。组件拆分与核心链路见 [architecture.md](architecture.md)，模块细则见 [server.md](server.md)、[daemon.md](daemon.md) 与 [storage.md](storage.md)。

1. **零 CGO Go 单二进制统一交付**
   - 协调服务端（Server）、本机守护进程（Daemon）、命令行（CLI）、工作台与观察页前端静态资源（`web/`）及内置协作技能模板统一编译进同一个纯 Go 可执行文件 `connie`，SQLite 使用纯 Go 驱动 `modernc.org/sqlite`，不引入 CGO 或外部运行时依赖，直接跨 Linux 与 macOS（`amd64`/`arm64`）静态打包（Windows 经 WSL 2 运行）。

2. **协调端与执行端数据隔离，统一走 HTTP 轮询与回执**
   - Server 与 Daemon 即使同机受管部署，也各自独占独立的 SQLite 数据库（`server.db` 与 `daemon.db`）和目录边界，不做跨库事务或共享文件路径。
   - 实时唤醒通道暂不启用（固定返回 `ws_wakeup=false`、`http_fallback=true`），Daemon 通过周期性分页扫描工作流、提交认领事件与投递回执推进协作状态。

3. **新建受控 Worker 强制用户审批，且一律以隔离无窗后台进程运行**
   - Router 申请新建受控 Worker 必须生成绑定角色、目录、工具、理由与期限的 `binding_hash`，经用户明确批准并由 Daemon 一次性消费批准票据后才允许启动。
   - 受控 Worker 使用独立于用户默认 `~/.codex` 的隔离家目录 `worker-home`，在 Daemon 子进程内经私有 `stdio` JSON-RPC（`codex app-server --listen stdio://`）后台拉起，强制核验只读无审批沙箱策略与工作目录，成功证据固定为 `visible=false`、`intervenable=false`，初始化通过后自动开启任务委派；启动失败保留 `unknown`/`failed` 证据，禁止自动重启或回退弹出终端窗口。

4. **受控宿主接入与已有会话自主协作（Cooperative）双轨并存**
   - 受控成员由 Daemon 托管原生会话排他轮次（`Reserve`/`Start`/`Release`），支持运行中原生 `steer` 与 `turn/interrupt` 中断，并以匹配的原生停止事件作为终态结算依据。
   - 外部已打开的本地会话通过 `connie attach` 经本机 Unix Socket 向 Daemon 提交本地登记摘要加入空间，服务端将其与受控工作队列隔离；自主成员自行拉取专属收件箱、经两阶段目录核验认领任务，并以 `self_report` 证据自报终态。

5. **以持久启动边界约束恢复，未获原生证据绝不盲目重跑**
   - Daemon 在调用宿主启动轮次前先将本地状态从 `claiming` 落盘为 `starting`，投递输入前先将工作项落盘为 `dispatching`。
   - 仅当持久记录证明从未调用宿主启动（`claiming`）时，才允许重放认领或按 `not_started` 结算；一旦进入 `starting` 或经历进程重启，仅凭匹配的宿主原生运行/终态证据对账恢复，缺失证据时保持 `unknown`，避免重复触发外部副作用。

6. **引导凭据仅存摘要，角色访问采用绑定代次的短时凭据与多层展示隔离**
   - 服务端仅持久化引导凭据与已签发凭据的 SHA-256 摘要，由 Daemon 按空间、会话、认领以及 `server_epoch`/`membership_epoch`/`router_epoch` 签发 30 分钟短时角色凭据；Server 重启轮换 `server_epoch` 后旧凭据立即失效并按原绑定续签。
   - 回环工作台专用路由仅暴露脱敏后的用户态投影；只读观察页（`/observe/`）采用独立的 HTTPS Origin、TLS 连接校验与专属 Cookie 隔离；结构化日志与 `connie logs` 强制执行事件白名单与标识符 SHA-256 摘要脱敏。
