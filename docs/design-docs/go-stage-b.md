# Go 单二进制运行说明

`connie up` 使用同一二进制启动 Go Server 和 Go Daemon。受管进程各自持有 SQLite 数据库，CLI 持有本机生命周期锁和私有配置。Server 通过 HMAC 挑战证明身份，Daemon 通过私有 Unix Socket 和 bearer 认证提供状态、会话、成员凭据与停机。目录和普通文件分别为 `0700`、`0600`。同一二进制用于本机开发、发行和容器。

## 本机流程

```sh
CGO_ENABLED=0 go build -mod=readonly -trimpath -o /tmp/connie ./server/cmd/connie
export CONNIE_HOME="$HOME/.connie-test"
/tmp/connie up --mock --no-open
/tmp/connie login
/tmp/connie collab start --session cs_review --cwd "$CONNIE_HOME/data/workspace" --goal "Review the project"
/tmp/connie inbox --session cs_review
/tmp/connie stop
```

真实模式使用默认的 `app-server`，也可显式使用 `--router-backend exec`。Router 和 Worker 的独立 Codex 配置分别位于 `router-home` 和 `worker-home`。Worker 通过 `session open --tool codex --cwd PATH` 或经用户批准的 spawn 启动。进程与原生线程使用同一批准目录，线程返回不同目录时启动失败。终端建立连接后可用 `delegate`、`takeover` 和 `start GOAL`。执行证据来自匹配的原生线程与回合。中断返回代表请求受理，匹配的原生终态才可提交停止证据。

## 协作协议

- `GET /v1/collab/daemons/:daemon/work` 沿用 `next_page_cursor`、`checkpoint_after` 和 `scan_complete`。超大条目按详情游标分块读取，必须匹配声明长度和 SHA-256。
- `POST /v1/collab/spaces/:space/cooperative-registrations` 由认证 Daemon 登记逻辑会话。成员凭据经 `/tokens` 绑定 daemon、空间、成员、session 和 membership epoch，最长有效期 30 分钟。成员可拉取 `GET .../workers/:worker/inbox`，提交 `POST .../workers/:worker/claims` 并用 `POST .../workers/:worker/inbox/:item/ack` 确认回复，CLI 对应命令为 `inbox --session CS_ID --ack ITEM_ID`。认领和报告分别持久保存稳定请求 ID。Daemon 在认领前通过 `cooperative-prepare` 核对成员代次及目录范围。成员和任务各有受限凭据。Server 单端重启后，CLI 收到 401 或服务端明确标记凭据失效的 403 时通过私有 IPC 请求 Daemon 续签，并沿用原请求重试一次。认领请求由 Daemon 执行同样的重试。续签核对原登记与成员代次，直接向当前 Server 签发，无需等到下一次轮询。Go IPC 保留 Server 的错误状态和代码。CLI 清理确认未提交或被明确拒绝的认领标记。首次 Unix socket 拨号失败属于确认未提交。无码代理拒绝保留原请求，供后续核对。
- Cooperative 结果使用 `completion_basis=self_report`。受控结果摘要与匹配的原生停止证据分别记录。无摘要时，由匹配停止事件的 ACK 完成结算，释放本机 Worker。Daemon 恢复时，只有已持久化的匹配终态或当前可核验的原生宿主能推进原 claim。无证据的运行保持 `unknown`。
- Router 的 finish 成功、同一 controller grant 的完整扫描确认认领已结算或取得匹配停止证据后，释放本机 Router 容量。受控认领遇到暂时失败时释放预留，并用原工作和请求身份继续核对。Server 在重放时检查当前任务取消标记。已取消的未启动认领按 `not_started` 结算。仅在已持久化的状态证明从未调用宿主启动时，允许在原会话继续启动或提交未启动结算。
- `artifact add` 拒绝发布默认 Codex 登录文件和 Connie 受管的私有凭据。
- Daemon 保存本机协作表、会话和恢复记录。从旧版本升级前先停止旧实例，保留原状态目录。

## 验证边界

Go 测试覆盖合成 RPC、Unix Socket 认证、SQLite 状态、cooperative 自报和 Server 与 Daemon 离线对账。黑盒生命周期需要 TCP 回环，真实 L2 另需具备授权的 Codex 登录和可见终端。受限环境中的跳过不能作为发布放行证据。
