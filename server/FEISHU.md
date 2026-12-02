# Feishu IM 与 HTTP 回调校验

## 将飞书群接到 Router

Connie Server 使用企业自建应用的 WebSocket 长连接，把飞书群接到项目。每个项目可关联一个群。同一机器人可关联不同项目的不同群，并共用一条连接。Router 使用真实 `app-server` 后端，Worker 启动审批在工作台处理。

1. 在飞书开放平台创建或选用企业自建应用并启用机器人。开通接收群聊 `@`、回复消息、读取单条引用消息的应用权限。使用表情回执时，也开通添加和删除表情的权限。自动补齐名称需要群信息及相应用户的查询权限，试点可用配置里的别名。
2. 将机器人注册到权限为 `0600` 的 `$CONNIE_HOME/config/feishu-bots.json`，填写下列数组里的真实值。默认 `CONNIE_HOME` 为 `~/.connie`。`bot_open_id` 可通过获取机器人信息接口取得，`tenant_key` 可从企业信息接口或飞书事件头取得。凭据由 Server 私有配置持有。选填 `owner_id` 可将机器人授权给指定 Connie 用户，默认是本机工作台的 `local-user`。 [机器人接口](https://open.feishu.cn/document/client-docs/bot-v3/bot-overview) · [飞书租户标识](https://open.feishu.cn/document/server-docs/api-call-guide/calling-process/get-access-token?lang=zh-CN)

   ```json
   [
     {
       "app_id": "cli_example",
       "tenant_key": "tenant_example",
       "bot_open_id": "ou_bot",
       "name": "Connie 测试机器人",
       "app_secret": "<App Secret>"
     }
   ]
   ```

3. 用 `connie up` 启动 Server。修改机器人注册表后重启 Server 以载入新凭据。打开目标项目的「设置 → 关联 IM」，选择「飞书」，选择机器人并填写群 ID 和授权成员，每行一个该应用视角的用户 `open_id`，可用 `ou_sender=林乔` 设置别名。保存即启用，选择「未关联」并保存可关闭。项目绑定可随时修改。
4. 用 `connie logs --component feishu --follow` 查看连接。注册表无法读取或接入锁被占用时，可用 `connie logs --component server` 查看启动原因。首次出现 `feishu.websocket_connected` 后，在开放平台配置长连接订阅 `im.message.receive_v1` 并发布版本。将机器人添加到目标群，由授权成员 `@机器人` 发送文本验证收发。 [飞书长连接](https://open.feishu.cn/document/ukTMukTMukTM/uYDNxYjL2QTM24iN0EjN/event-subscription-configure-)

接入进程确认授权后保存消息，异步贴 `GoGoGo`。Router 的最终答复沿用工作台的 `reply` 事件，按原飞书消息回帖，飞书确认发送后换成 `DONE`。超过单条回复限制的内容分条回复。投递失败、Router 回合取消或结束时没有可发送文本，均会清掉 `GoGoGo`。未收到终态时，接收表情保留两小时。表情调用失败记录为 `feishu.reaction_failed`，正式消息可继续投递。 [回写流程](../docs/technical-design/architecture.md#pmo-最终回复写回流程)

绑定保存在 Server 数据库。飞书入站、日志游标和回复发送进度保存在 `$CONNIE_HOME/data/feishu-im.db`，重启后继续处理。回复发送 50 分钟后仍无确认时，接入模块停止自动重试并保留待核对状态，通过 `feishu.reply_unconfirmed` 事件里的飞书消息和 Connie 回复摘要关联诊断。受管 Server 的飞书日志写入 `$CONNIE_HOME/logs/feishu.log`。 [日志说明](pkg/log/LOGGING.md)

独立部署的 Server 可通过 `--feishu-bots PATH` 指定同样格式的私有注册表。既有单群脚本仍可用 `connie feishu run [--config PATH]`，从 `$CONNIE_HOME/config/feishu.json` 读取绑定，从 `CONNIE_FEISHU_APP_SECRET` 或私有 `config/feishu-secret` 读取 App Secret。两种方式共用本机飞书接入锁，使用项目关联方式前需停止旧接入进程。

## HTTP 回调校验

The official Go SDK implements signing in [event.Signature](https://raw.githubusercontent.com/larksuite/oapi-sdk-go/v3_main/event/event.go). It computes lowercase hex SHA-256 over the concatenation of the timestamp header, nonce header, app EncryptKey and exact HTTP body bytes, in that order. The SDK dispatcher uses the same [VerifySign](https://raw.githubusercontent.com/larksuite/oapi-sdk-go/v3_main/event/dispatcher/dispatcher.go) for generic events and V2 callbacks. Its headers are `X-Lark-Request-Timestamp`, `X-Lark-Request-Nonce` and `X-Lark-Signature`. The local test includes fixed signatures calculated independently with Node crypto.

The same SDK file documents `EventDecrypt` through its implementation. Decode the base64 ciphertext, use SHA-256 of the EncryptKey as the AES-256 key and the first 16 decoded bytes as the CBC IV, then decrypt the remaining full blocks. The SDK extracts the plaintext from the first opening brace through the last closing brace. The verifier retains that extraction rule without imposing padding or prefix semantics. It rejects malformed base64, missing or partial CBC blocks, and malformed extracted JSON. It authenticates the exact outer HTTP bytes before reading any ciphertext.

## Local verification policy

- A server owner supplies `Options.FeishuApps`. A caller invokes `Server.VerifyFeishu` with the app ID from trusted endpoint configuration. Every signed V2 delivery must match the configured app, tenant, and verification token. The verifier accepts signed plaintext V2 JSON and signed encrypted wrappers. It uses constant-time comparisons for the signature and token.
- Requests must be identity-encoded JSON POSTs with a 1 MiB raw-body cap. JSON must be one object with unique keys and valid Unicode scalars. Feishu fields use Feishu types, with strings for identity fields and ordinary JSON numbers allowed elsewhere. Feishu timestamps in the payload are not used for freshness. The signature headers must be single-valued, and the signed timestamp must be Unix seconds within five minutes of server time in either direction. Successful signed deliveries reserve their nonce in SQLite per app through the final acceptable second. Use a stable, synchronized server clock. Event-ID business deduplication is a separate responsibility.
- The SDK's `AuthByChallenge` checks the verification token. The local unsigned challenge path accepts only the three-field plaintext challenge object and can return only a challenge. A future HTTP caller should JSON-encode the returned value as `{"challenge": value}`. A wrapped challenge still requires a valid signature before decryption, so unsigned encrypted URL challenges are unsupported. Legacy schema and SHA-1 card signing are unsupported.
- V2 `card.action.trigger` requires a registered app-scoped operator. The action value provides only an opaque lookup reference. A server-owned resolver must return the original card message, registered initiator, original dispatch snapshot, button decision, binding hash and expiry. The verifier matches the app, tenant, operator and card, verifies executor/agent registration and recomputes both frozen hashes. The resolver must look up an existing server-owned record and must not infer one from request text or mutate business state. A future task handler must atomically compare the normalized confirmation with the persisted task and gate before consuming the decision.

### HTTP Integration status

The opt-in production IM connector uses WebSocket events. `VerifyFeishu` remains a library interface for trusted embedding, with no mounted HTTP callback route. The fixture executor remains available in mock mode. Offline tests exercise the verifier directly and existing HTTP handlers with recorder requests and temporary SQLite databases.
