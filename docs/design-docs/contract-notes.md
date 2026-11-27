# Connie F1 公共协议

按 2026-11-23 技术评审完成小修，F1 契约冻结。冻结仅覆盖契约。当前目录是独立草稿，尚无本地 HEAD。Server 侧预期使用 Go，本地 CLI/daemon 使用 Node.js JavaScript。首版会话映射依据 Codex app-server 默认协议的离线能力报告，按线程串行。

## 线格式

[JSON Schema Draft 2020-12](../../contracts/v1.schema.json) 定义闭合对象。信封包含 `version: 1`、`type`、`message_id` 和分类 `payload`。各 payload 共用 `task_id`、`idempotency_key` 和 `content_hash`。仅接受版本 1，其他版本直接拒绝并记录 `unsupported_version`，禁止降级解释或执行。confirmation 通过已登记任务与 `content_hash` 核对内容。

| 类型 | 专用字段 |
| --- | --- |
| `dispatch` | `source.message_ref`、`initiator`、`authorization_ref`、`target`、`instruction`、`input_artifacts`（逐项 `artifact_id`、`hash`）、`constraints`（`workdir`、有序 `action_scope`） |
| `confirmation` | 来源、身份、授权、目标字段同 dispatch，另有 `decision`（`approve`/`deny`）、`expires_at`（Unix 毫秒，排他上界）、`binding_hash` |
| `cancel_request` | `target`、`reason` |
| `status` | `event_seq`、`execution_state`，按状态携带 `threadId`、`turnId`、`evidence`、`error` |
| `result` | 终态 status 字段，加 `summary`、`artifact_ids` |
| `artifact_manifest` | `artifact_id`、`hash`（文件原始字节 SHA-256）、`size`（字节数）、`type`（媒体类型）、`local_ref`（本地不透明引用） |
| `sync` | `event_seq`、`last_event_seq`、`execution_state`，已知时携带 `threadId`、`turnId`，有已持久化结果时携带 `result_ref`（对应 result 的幂等键） |

`target` 含 `executor_id`、`agent_id` 和显式 `mode`。`bind_existing` 要求用户指定原生 `target.threadId`，且须验证能安全接入。`create_managed` 表示显式新建，目标快照省略 `threadId`。创建成功后持久绑定并在回报携带实际 `threadId`，启动后关联 `turnId`。发取消请求时也使用原始目标快照，接收端根据已登记的任务与执行映射定位当前 turn。原目标与已分配线程分别持久化。

## SHA-256 规范化

先严格解码，再验证消息结构。Go 和 JS 都须拒绝 BOM、非法 UTF-8、解码后重复的对象键和非配对代理项，并在有损替换或覆盖前检查。整数字段的原始 token 必须匹配 `0|[1-9][0-9]*`（完整匹配），逐字段校验 schema 范围且不得超过 9007199254740991。禁止小数、指数及负零。Go 须在转浮点前核对 token，JS 也须在数值转换丢失原始拼写前检查。普通 JSON Schema 无法检查原始数字拼写。字符串使用解码后的 Unicode 标量，保留大小写、空白、换行和原始 Unicode 组合。数组保留次序及重复项。

按下列固定投影取值。方括号表示数组，字符串常量带引号。

- `T = [executor_id, agent_id, mode, threadId]` 用于 `bind_existing`。对 `create_managed`，`T = [executor_id, agent_id, mode]`。
- `content_hash` 投影为 `["connie:f1:task", T, instruction, [[artifact_id, hash], ...], [workdir, action_scope]]`。
- `binding_hash` 投影为 `["connie:f1:confirmation", task_id, content_hash, T, decimal(expires_at)]`。期限先验证为正安全整数（最大 9007199254740991），再格式化为无符号、无前导零的十进制字符串。
- 字符串编码为 ASCII `s` + UTF-8 字节数的十进制 + ASCII `:` + 原始 UTF-8 字节。数组编码为 ASCII `a` + 元素数的十进制 + ASCII `:` + 依次拼接的元素编码。数字计数统一无前导零，零写为 `0`。编码无需 JSON 重序列化、转义、分隔符或尾随换行。
- 输出 SHA-256 摘要的 64 位小写十六进制。Go 可用 `len(s)` 计 UTF-8 字节，`strconv.Itoa` / `strconv.FormatInt` 写十进制，`crypto/sha256` 与 `encoding/hex` 生成摘要。JS 参考实现使用 `Buffer` 与 `node:crypto`。

[固定向量](../../tests/fixtures/contracts/hash-vectors.json) 包含双方可比对的投影、规范化字节 hex 和摘要，覆盖两种目标模式、确认期限、空数组、中文、补充平面字符、换行和分解 Unicode。消息 ID、幂等键、来源、身份和授权引用由各自的信任和去重规则验证。确认的 approve/deny 决定由已验证的回调及持久化待确认记录约束，绑定哈希用于比对任务快照与期限。

## 消费端语义

- 认证连接并核对登记的 executor、Agent、本人身份及来源授权。Server 对飞书事件和卡片验签、防重放、核对本人及原消息。本人明确指令可授权该项工作，代委派须验证原授权引用和范围。授权无法证实或超范围时先向本人发确认卡片。身份及引用使用非空、不透明、大小写敏感的字符串精确匹配。昵称与字符串外观不构成信任依据。`source.message_ref` 必须解析到已验证原消息，`initiator` 必须匹配登记身份，`authorization_ref` 指向已验证授权记录，拒绝客户端自报授权。`action_scope` 仅为约束标签，任意标签或空数组均不授予权限。
- 对照持久化待确认记录核对来源、本人、任务、输入、目标、模式、线程意图和原期限。期限从 Server 创建并持久化待确认记录时起算，按技术评审推荐默认 10 分钟、上限 30 分钟。接收 Server 按 `now >= expires_at` 判定过期。原绑定不可延长，修改期限须新建绑定并重新确认。拒绝关闭该任务，不自动换 ID 重求确认。重复回调返回原决定，确认消费与派发资格原子更新。内容变化须重新取得适用授权。
- `message_id` 按传输跳及已认证连接上下文去重。持久化业务去重键为 `(task_id, type, idempotency_key)`，重传保留原键，不同业务事件使用新键，重连仍依赖该业务键。重算 dispatch 哈希，同一任务不同 hash 拒绝且保留原快照。同任务同 hash 的重放只返回现状。已消费的幂等键与业务内容冲突时拒绝，结果和原飞书回复位置按稳定结果版本去重。
- 本地持久接受后才可启动。`accepted` 表示已持久接收，`running` 需要实际 turn 启动证据。崩溃、启动结果不明或断线后证据不足时进入 `unknown`，禁止自动 start，只能核对已有执行。按已绑定线程串行，无法确认安全接入时等待或拒绝。
- `status` 与 `result` 使用任务级持久递增 `event_seq`。每条新事件使用新序号，重放保留原序号与内容。序号相同且内容冲突时拒绝，较旧事件不能回滚状态。sync 是快照，`event_seq` 为快照对应的本地事件序号，`last_event_seq` 为对账对端已确认的连续水位（0 表示尚无），不得高于快照序号。水位作用域为该任务、已登记执行端和对账对端，不能跨任务或跨执行端比较，也不是所见最大序号。`result_ref` 按同任务 `type=result` 的幂等键解析并核对内容 hash 和执行映射。对账只定位、补报原事件或结果，不触发启动。终态 sync 用于定位有证据的 status/result，单独收到快照时不能晋升到终态。
- 取消请求只记 `cancel_requested`。interrupt 回执只证明请求受理。已启动 turn 的终态须由对应 `threadId` 和 `turnId` 的原生结果验证，`completed`、`failed`、`interrupted` 分别映射为 `succeeded`、`failed`、`cancelled`。`start_revoked` 仅用于能证明从未启动且启动资格已原子撤销的取消。进程退出不能独立作为 turn 证据。`error` 含稳定 `code` 与简短 `message`。完成和取消竞态保留有证据的结果与已发生的副作用。
- 成果上传需认证并绑定任务，执行目录、链接、大小和类型检查。Server 校验上传副本字节的 hash 与 size 后发布，避开 PC 路径读取。同一 ID 不同 hash 拒绝，内容变化分配新 ID，上传中断时保持不可用。飞书发送结果不明时标记 `unknown` 并核对回执，无法核对时等待处理，禁止自动重发。

## 错误、接收限制与验证范围

- 最小稳定错误码为 `invalid_hash`、`hash_conflict`、`expired`、`denied`、`unauthorized`、`unknown_execution`、`cancel_requested`、`unsupported_version`、`turn_failed`。schema 保持开放字符串。未知 code 原样保留为普通失败信息，不得使状态机崩溃或自动重试执行。错误信息本身不能证明 `failed`，`cancel_requested` 也不能证明 `cancelled`。
- 首版推荐配置为单成果 32 MiB、单任务输入与输出成果合计 64 MiB、单控制消息 1 MiB、每项标识及引用 1 KiB，均按实际字节计算，文本按 UTF-8。成果实际字节须校验并累计，同一固定成果的重传不重复计额。媒体类型显式配置白名单，首版可用 `text/plain`、`text/markdown`、`application/json`。
- [消息样例](../../tests/fixtures/contracts/messages.json) 中复用任务 ID 和序号的合法样例是独立分支，不能作为顺序日志接收。`valid` 仅表示结构合法，无法证明顺序一致、授权有效或成果字节正确。

从草稿根目录运行 `node --test tests/integration/contract-test.mjs`。12 项测试覆盖七类消息样例、四个固定 hash 向量和简化的重放、确认、启动及取消语义模型，结构测试只覆盖现有 schema 关键字子集。同任务异 hash 有语义模型检查，同成果 ID 异 hash 仍是实现要求。证据枚举的原生结果须由可信 Adapter 核验。严格解码、Go 一致实现、鉴权、持久化原子性、崩溃恢复及成果上传仍待实现验证。完整 L1、真实 Codex/Claude、真实 Router、L2 会话和 L3 两机飞书均未验收。
