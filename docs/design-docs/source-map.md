# 设计沿革按现行证据取舍

## 旧稿解释设计取舍

表内标题用于定位原设计。当前实现以本仓库源码为依据。历史草稿的部署、代码清单和验收结论按各自范围解读。没有独立正文或只含范围证据的材料不补写推测内容。

| 来源标题和版本 | 迁入仓库的位置与内容 | 未迁入的内容 | 理由 |
| --- | --- | --- | --- |
| Connie 飞书 Super Always-on Agent 融合方案 v0.8（原稿与恢复副本） | [恢复](recovery.md)保留重复投递、连续确认和取消须有证据的原则。 | 长期记忆、团队范围、常驻协作运行和早期部署。 | 历史方案，后续缩小范围。恢复副本同题，重复内容只迁一次。 |
| Connie 飞书 Super Always-on Agent 技术设计 v0.9（两份同题近似稿） | [架构](architecture.md)保留双域职责。[协议](protocol.md)和[恢复](recovery.md)保留持久接收与未决隔离。 | 独立 Attempt、复杂控制面、长期记忆、乱序保存和扩展接口。 | 后续简化。现行任务级序号拒绝缺口，而旧稿容许暂存乱序。 |
| Connie 技术设计 v0.10（独立正文） | 以同版评审正文为依据。 | 独立稿正文。 | 可用材料中无独立文件，清单记载原载体为 0 字节。评审正文提供同版内容。 |
| Connie 技术设计 v0.10：让多个 Agent 简单、高效地协同完成工作（评审正文） | [架构](architecture.md)保留执行与协调分责。[存储](storage.md)保留两库和制品字节上盘。[恢复](recovery.md)保留授权与重放边界。[架构](architecture.md)分别说明执行与成果披露授权。 | 任务依赖图、并行分工、成果验收平台和细粒度成果访问模型。 | 协作中心范围后由 v0.11 和 v0.12 收窄。当前未实现团队成果受众与分享策略。 |
| Connie 技术设计 v0.11：单用户、本地 Agent、简单协同 | [架构](architecture.md)保留简化后的委派流程和 §4.3 的历史取舍。执行授权不包含成果披露，个人版默认成果先回所有者。 | Server 和执行 Agent 同机的假设，以及把历史默认受众当成现行规则。 | v0.12 改为两主机。现行只记录模拟回复，团队分享策略未实现。 |
| Connie 技术设计 v0.12：Server 在开发机，执行 Agent 在用户本地电脑 | [架构](architecture.md)保留两域与独立飞书渠道。[存储](storage.md)保留两库及制品归属。[恢复](recovery.md)保留确认边界。[架构](architecture.md)保留 §5.2 至 §5.4 的执行与披露区分。 | 两机 WSS 和 HTTPS 的实现结论、仅一张本地表的完整性主张及历史个人受众默认的现行化。 | 两机传输未落地和验证，现行 HTTP 与三张本地表以源码为准。历史受众默认不规定团队策略。 |
| Connie 第一版架构建议（Server / daemon / Agent v0.1） | [架构](architecture.md)保留 daemon 主动连接。[恢复](recovery.md)保留重连不重开任务。 | WebSocket 默认方案、受管进程组和旧 Attempt 接口。 | 预实施建议，当前使用 HTTP 与任务级信封。 |
| Connie 首片实施任务书（最终合并稿） | [协议](protocol.md)保留任务字段与目标。[恢复](recovery.md)保留确认、取消和分层证据。[存储](storage.md)核对精简表。 | 独立真实 Router、生产卡片回调、按当时阶段整理的分工和验证。 | 真实入口未落地，冻结接口与当前证据替代拟议条目。 |
| 首片任务书补充约束 | [架构](architecture.md)保留两端部署边界及 Compose 模拟限制。[存储](storage.md)保留独立持久化目录。 | 当时的工具链探测、依赖状态和外部操作授权。 | 历史环境事实，当前依赖和运行证据另查仓库。 |
| Connie T-3 最小真实协议接线任务书 | [协议](protocol.md)记录候选映射和受控宿主。[恢复](recovery.md)保留精确绑定与排他。 | 候选帧未经核验的假设、外部参考代码和现场操作步骤。 | 当前代码已演进，真实协议仍未验证，外部资料不入库。 |
| F1 契约评阅 | [协议](protocol.md)保留版本、连续水位、错误。[恢复](recovery.md)保留确认期限与终态证据。 | 草稿测试命令和早期状态报告。 | 冻结契约以 [CONTRACT-NOTES.md](../../CONTRACT-NOTES.md)和当前实现为准。 |
| Connie 基础设施选型（原稿） | [架构](architecture.md)保留 Go 与 Node 分工。[存储](storage.md)记录 SQLite。[日志](logging.md)保留 stderr、固定原因、字段白名单、同源字节摘要和宿主轮转。 | 旧依赖探测、未采用框架以及跨端已有相同输出保护的假设。 | 旧清单已替代。Go 仍使用标准库，Node 已用 `pino 10.4.0`。Go 未实现 Node 的缓冲与故障计数。 |
| Connie 基础设施选型（修正稿） | [日志](logging.md)保留日志 EPIPE 与网络结果不明的区分、背压丢弃、限时排空、脱敏第二道保护和轮转责任。[恢复](recovery.md)承接网络结果不明时的原操作补报。 | Pino 未声明、未锁版本及 Node 自制日志的结论。拟议的通用异步保护没有作为 Go 现行能力迁入。 | 当前 [包清单](../../package.json)和[锁文件](../../package-lock.json)已声明并锁定依赖。Go 和 Node 的输出故障处理不同，异步证据仍有缺口。 |
| Connie 观察与 adapter 后续任务书 | [架构](architecture.md)记录观察策略。[存储](storage.md)与[恢复](recovery.md)记录同库原子投影和异步操作边界。 | 独立 journal 候选与旧部署状态。 | 同库实现已替代独立库。Compose 运行仍未验证。 |
| Connie MVP 阻断评审 | [恢复](recovery.md)保留取消后接收匹配结果和分层验收。[协议](protocol.md)记录现行 ACK。 | 沿用当时的单项阻断判定、测试数字和环境障碍。 | 历史快照。当前源码和仓库历史模拟证据范围不同。 |
| Connie Web 范围证据 | [架构](architecture.md)链接[观察页设计](../DESIGN.md)和仓库观察说明。 | 第三方界面与内部资料。 | Connie 的范围由本仓库观察文档确定，第三方材料不入库。 |
| Codex 0.171.0 工作区审批路径核对 | [协议](protocol.md)只引用当前受控宿主明示的准入边界。 | 沙箱审批研究、内部操作与环境诊断。 | 该材料不定义 Connie 协议或运行能力。 |
| Server 日志说明与 Local daemon 日志说明（Round 4） | [日志](logging.md)记录字段、原因、背压、计数、退出及历史验证范围。 | 将监听、异步管道或轮转记为通过。 | 两份说明均按各自范围记录。历史环境阻塞未提供运行证据。 |

## 本次基线的架构参考

| 来源 | 采用范围 | 不迁入的内容与状态 |
| --- | --- | --- |
| Multica 方案 2（托管新会话）的架构思路 | [Router 与本地协同基线](router-local-collab.md)借鉴后台新建托管会话、独立会话环境和任务协调思路，仅作架构参考。 | 不迁入源码及其位置，不迁入默认放行权限模型。Connie 首期协作实现及验证见[执行计划](../exec-plans/router-local-mvp.md)。未来方案 3 是 Connie 的宿主替换方向，不是该参考的对等物。 |

## 当前来源用于复查实现

| 主题 | 实现与契约 | 验证范围 |
| --- | --- | --- |
| 两端存储、迁移和制品 | [Go Store](../../server/store.go)、[来源迁移](../../server/observer_read.go)、[Node Store](../../local/store.mjs)、[Go 制品](../../server/artifacts.go)、[Node 制品](../../local/artifacts.mjs) | 现行源码与字段对应，未运行迁移或制品流程。 |
| 授权、事件、恢复 | [Go HTTP](../../server/http.go)、[任务](../../server/task.go)、[事件](../../server/events.go)、[daemon](../../local/daemon.mjs)、[F1 传输](../../TRANSPORT.md) | 现行处理与契约，历史运行范围见[仓库说明](../../README.md)。 |
| 日志字段与目标 | [Go 日志](../../server/logging.go)、[Node 日志](../../local/logging.mjs)、[Server 容器配置](../../compose.yaml) | 现行代码与静态配置。真实管道故障、Compose 运行和采集器轮转待核。 |
| 执行与观察入口 | [CLI](../../local/cli.mjs)、[受控宿主](../../local/controlled-host.mjs)、[观察说明](../../server/OBSERVER.md) | 现行 CLI 使用 fake。真实适配器与生产接入待核。 |

来源更新、设计被替代或运行证据变化时，维护者更新对应行及目标页。

阶段 2B 以《Real Local Codex Host 接入 CollabDaemon 与 P0/P1 缺陷修复最小可用方案》、冷启动验收门禁和阶段一评审报告为输入。分别迁入能力探测、真实宿主装配、闭环验收与受控停机、SQLite 诊断和入口校对。普通 Codex TUI 迁入、实际模型与目标平台证据仍待独立验收。
