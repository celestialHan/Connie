# 已有会话自主加入实施记录

状态为**已实施、待独立验收**。基线 `44477d2`，分支 `connie/attach-existing-session-20261127`。

| 第 10 章 | 实现 |
| --- | --- |
| 1. 契约 | 协作 schema、fixture 和接口语义加入模式、显示名、成员代次、固定能力及自报证据。旧记录保留回退。 |
| 2. 存储 | 迁移旧受控成员元数据，保留证据和唯一约束。新增收件、任务索引和已用登记摘要。 |
| 3. 注册与凭据 | 本机受认证 IPC 协调 Daemon 注册。成员和任务短时凭据各自绑定模式、grant、会话与代次。 |
| 4. 自主工作流 | 支持收件分页、ACK、目录核准、原子认领、连续报告、自报终态、取消与退出。 |
| 5. Router 和投影 | 自主队列与活动认领从受控工作扫描中过滤。Router 答复进入指定成员收件箱。用户投影提供名称、模式及自报依据。 |
| 6. Daemon | 私有接口完成注册、目录核验、状态、短时凭据续期与退出确认。保存本机登记摘要。 |
| 7. 受控宿主 | 原 proof、输入占用、排他、lease、对账、双完成证据和审批门禁继续适用。宿主入口额外拒绝自主执行模式。 |
| 8. CLI | 首次 attach 生成逻辑会话 ID。私有绑定、锁、游标和持久待发请求支持多会话与重试。 |
| 9. 受管实例 | 回环地址和私有连接文件校验，Server 与 Daemon 能力版本发现，受管模板版本更新。 |
| 10. 工作台 | 名称、模式、短 ID 回退及会话自报以 DOM 文本渲染。 |
| 11. 指引 | CLI 帮助、双语 README 和 Skill 包含真实命令。 |
| 12. 测试 | 增加 Go、Node、工作台、契约与跨进程用例。见下方验证记录。 |

本次协作模式对应 `/v1/collab` 和工作台，F1 信封、F1 传输以及观察路由契约的写回项不适用。产品、架构、存储、协议、恢复、决策、Router、日志、工作台、质量、接口用例及技术债已同步。

## 验证记录

| 命令 | 结果 |
| --- | --- |
| `GOCACHE=/tmp/connie-attach-gocache go test -race -mod=readonly ./web ./server/...` | 通过，覆盖 Web、Server 和 Server 命令包。 |
| `node --test tests/integration/contract-test.mjs` | 通过。 |
| `node --test --test-isolation=none web/workbench.test.mjs` | 11 项通过。 |
| `node --test local/collab.test.mjs` | 通过。 |
| `git diff --check` | 通过。 |

补充核验涉及的 JavaScript 语法和冻结观察资源。CLI 和管理回归共 13 项通过，管理 doctor 用例因缺少其安装位置的 Server 二进制而跳过。

跨进程 HTTP L1 已尝试，当前沙箱在 `127.0.0.1` 的监听探测返回 `EPERM`。独立验收需核查真实桌面、普通终端、Skill 加载和浏览器交互。

## 修改文件

### Server

- `server/OBSERVER.md`
- `server/collab.go`
- `server/collab_cooperative.go`
- `server/collab_cooperative_test.go`
- `server/collab_http.go`
- `server/collab_store.go`
- `server/collab_user.go`
- `server/collab_work.go`
- `server/errors.go`

### 本地 CLI 和 Daemon

- `local/collab-cli.mjs`
- `local/collab-daemon.mjs`
- `local/collab.test.mjs`
- `local/cooperative-control.mjs`
- `local/cooperative-session.mjs`
- `local/daemon-control.mjs`
- `local/http.mjs`
- `local/manage-files.mjs`
- `local/manage.mjs`
- `local/managed-daemon.mjs`
- `local/real-codex-host.mjs`
- `local/session-state.mjs`
- `local/store.mjs`
- `local/worker-queue.mjs`
- `local/worker-session.mjs`

### 契约、集成与工作台

- `contracts/collab-v1.schema.json`
- `tests/fixtures/contracts/collab-v1.json`
- `tests/integration/contract-test.mjs`
- `tests/integration/http-l1-daemon.mjs`
- `tests/integration/http-l1.mjs`
- `web/README.md`
- `web/workbench.js`
- `web/workbench.test.mjs`

### 说明与 Skill

- `README.md`
- `docs/DESIGN.md`
- `docs/PRODUCT_SENSE.md`
- `docs/design-docs/architecture.md`
- `docs/design-docs/decisions.md`
- `docs/design-docs/index.md`
- `docs/design-docs/logging.md`
- `docs/design-docs/protocol.md`
- `docs/design-docs/recovery.md`
- `docs/design-docs/router-local-collab.md`
- `docs/design-docs/storage.md`
- `docs/exec-plans/connie-attach-existing-session-20261127.md`
- `docs/exec-plans/tech-debt-tracker.md`
- `docs/testing/README.md`
- `docs/testing/interface-cases/cases.md`
- `skills/collab/SKILL.md`
