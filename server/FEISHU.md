# Feishu IM 与 HTTP 回调校验

## 将飞书群接到 Router

`connie feishu run` 使用企业自建应用的 WebSocket 长连接，把一个飞书群接到一个已存在的本机 Space。它需要运行真实 `app-server` Router 的 Connie 实例。Worker 启动审批可在工作台处理。

1. 在飞书开放平台创建或选用企业自建应用并启用机器人。开通接收群聊 `@`、回复消息、读取单条引用消息的应用权限。使用表情回执时，也开通添加和删除表情的权限。自动补齐名称需要群信息及相应用户的查询权限，试点可用配置里的别名。
2. 将下列 JSON 写入权限为 `0600` 的 `$CONNIE_HOME/config/feishu.json`，填写真实 ID。`allowed_senders` 的键是该应用视角下的用户 `open_id`，值可留空以尝试查询。机器人 `open_id` 可通过获取机器人信息接口取得，`tenant_key` 可从飞书事件头或企业信息接口取得。默认 `CONNIE_HOME` 为 `~/.connie`。 [机器人接口](https://open.feishu.cn/document/client-docs/bot-v3/bot-overview) · [飞书租户标识](https://open.feishu.cn/document/server-docs/api-call-guide/calling-process/get-access-token?lang=zh-CN)

   ```json
   {
     "app_id": "cli_example",
     "tenant_key": "tenant_example",
     "bot_open_id": "ou_bot",
     "chat_id": "oc_test_group",
     "chat_name": "Connie 测试群",
     "space_id": "space_example",
     "allowed_senders": {"ou_sender": "林乔"},
     "disable_reactions": false
   }
   ```

3. 将 App Secret 写入权限为 `0600` 的 `$CONNIE_HOME/config/feishu-secret`，或通过 `CONNIE_FEISHU_APP_SECRET` 传给接入进程。命令默认使用本机 Connie 管理的 `user` 凭据，也支持 `CONNIE_USER_TOKEN` 指定有目标 Space 权限的用户凭据。
4. 启动 `connie feishu run`，在另一个终端用 `connie logs --component feishu --follow` 查看日志。出现 `feishu.websocket_connected` 后，在开放平台配置长连接订阅 `im.message.receive_v1` 并发布版本。将机器人添加到目标群，由授权用户发送 `@机器人` 文本验证收发。可用 `--config PATH` 指定配置文件，文件及其父目录仍须为本机用户私有。 [飞书长连接](https://open.feishu.cn/document/ukTMukTMukTM/uYDNxYjL2QTM24iN0EjN/event-subscription-configure-)

接入进程确认授权后保存消息，异步贴 `GoGoGo`。Router 的最终答复沿用工作台的 `reply` 事件，按原飞书消息回帖，飞书确认发送后换成 `DONE`。超过单条回复限制的内容分条回复。投递失败、Router 回合取消或结束时没有可发送文本，均会清掉 `GoGoGo`。未收到终态时，接收表情保留两小时。表情调用失败记录为 `feishu.reaction_failed`，正式消息可继续投递。 [回写流程](../docs/technical-design/architecture.md#pmo-最终回复写回流程)

入站、日志游标和回复发送进度保存在 `$CONNIE_HOME/data/feishu-im.db`，重启后继续处理。回复发送 50 分钟后仍无确认时，接入进程停止自动重试并保留待核对状态，通过 `feishu.reply_unconfirmed` 事件里的飞书消息和 Connie 回复摘要关联诊断。接入进程的 JSON 日志写入 `$CONNIE_HOME/logs/feishu.log`，使用固定原因码和可用的 HTTP 状态。 [日志说明](pkg/log/LOGGING.md)

## HTTP 回调校验

The official Go SDK implements signing in [event.Signature](https://raw.githubusercontent.com/larksuite/oapi-sdk-go/v3_main/event/event.go). It computes lowercase hex SHA-256 over the concatenation of the timestamp header, nonce header, app EncryptKey and exact HTTP body bytes, in that order. The SDK dispatcher uses the same [VerifySign](https://raw.githubusercontent.com/larksuite/oapi-sdk-go/v3_main/event/dispatcher/dispatcher.go) for generic events and V2 callbacks. Its headers are `X-Lark-Request-Timestamp`, `X-Lark-Request-Nonce` and `X-Lark-Signature`. The local test includes fixed signatures calculated independently with Node crypto.

The same SDK file documents `EventDecrypt` through its implementation. Decode the base64 ciphertext, use SHA-256 of the EncryptKey as the AES-256 key and the first 16 decoded bytes as the CBC IV, then decrypt the remaining full blocks. The SDK extracts the plaintext from the first opening brace through the last closing brace. The verifier retains that extraction rule without imposing padding or prefix semantics. It rejects malformed base64, missing or partial CBC blocks, and malformed extracted JSON. It authenticates the exact outer HTTP bytes before reading any ciphertext.

## Local verification policy

- A server owner supplies `Options.FeishuApps`. A caller invokes `Server.VerifyFeishu` with the app ID from trusted endpoint configuration. Every signed V2 delivery must match the configured app, tenant, and verification token. The verifier accepts signed plaintext V2 JSON and signed encrypted wrappers. It uses constant-time comparisons for the signature and token.
- Requests must be identity-encoded JSON POSTs with a 1 MiB raw-body cap. JSON must be one object with unique keys and valid Unicode scalars. Feishu fields use Feishu types, with strings for identity fields and ordinary JSON numbers allowed elsewhere. Feishu timestamps in the payload are not used for freshness. The signature headers must be single-valued, and the signed timestamp must be Unix seconds within five minutes of server time in either direction. Successful signed deliveries reserve their nonce in SQLite per app through the final acceptable second. Use a stable, synchronized server clock. Event-ID business deduplication is a separate responsibility.
- The SDK's `AuthByChallenge` checks the verification token. The local unsigned challenge path accepts only the three-field plaintext challenge object and can return only a challenge. A future HTTP caller should JSON-encode the returned value as `{"challenge": value}`. A wrapped challenge still requires a valid signature before decryption, so unsigned encrypted URL challenges are unsupported. Legacy schema and SHA-1 card signing are unsupported.
- V2 `card.action.trigger` requires a registered app-scoped operator. The action value provides only an opaque lookup reference. A server-owned resolver must return the original card message, registered initiator, original dispatch snapshot, button decision, binding hash and expiry. The verifier matches the app, tenant, operator and card, verifies executor/agent registration and recomputes both frozen hashes. The resolver must look up an existing server-owned record and must not infer one from request text or mutate business state. A future task handler must atomically compare the normalized confirmation with the persisted task and gate before consuming the decision.

### HTTP Integration status

The opt-in production IM process uses WebSocket events. `VerifyFeishu` remains a library interface for trusted embedding, with no mounted HTTP callback route. The fixture executor remains available in mock mode. Offline tests exercise the verifier directly and existing HTTP handlers with recorder requests and temporary SQLite databases.
