# Connie

**Bring your team's local Codex sessions into one project.**

[中文](README.md) · [Quick start](#quick-start) · [Example](#example) · [Attach a session](#attach-a-session) · [Architecture](docs/architecture.md) · [Security](docs/security.md)

Give the **Router** a goal in one conversation. It divides the work, follows up on blockers, checks the evidence and brings the answer back to you. Each **Worker** runs on a team member's computer. You can bring in a session that already knows the codebase or start a fresh one for an independent review.

Connie currently supports Codex. One Go binary includes the CLI, web workbench, Server and Daemon. Run everything on one machine or share a Server while each teammate runs a local Daemon.

```mermaid
flowchart LR
    U["User"] -->|Goal| R["Router"]
    R -->|Assign work| A["Existing Worker · prior context"]
    R -->|Start after approval| B["New Worker · fresh session"]
    A -->|Results| R
    B -->|Results| R
    R -->|Check and deliver| U
```

## Quick start

**Paste this into Codex.**

```text
Help me install and start Connie using the README at
https://github.com/celestialHan/Connie.
Use the latest compatible stable release (vX.Y.Z). Build from source only
if no suitable package exists. Stop if verification fails.
Use a separate directory and a free port. Preserve existing instances.
Check Codex CLI and connie status. Verify the workbench loads, then send
me its URL and the stop command. Leave sign-in and approvals to me.
```

Open the URL Codex returns. When the Router is ready, click **创建项目** (Create project) and ask the Router “What is 17 × 23?” A reply of **391** verifies the round trip.

<details>
<summary>How do I sign in to Codex after startup?</summary>

Install Codex CLI 0.165.0 or later on the machine that will run your agents. If you installed Codex after starting Connie, run `connie stop` followed by `connie up`. The Router and managed Workers use separate profiles by default. On first startup, `degraded` with reason `isolated_home_not_logged_in` means the isolated profile still needs to sign in.

If you configured [Google owner sign-in](#workbench-approvals), click **登录 Codex** in the workbench and follow the browser prompts. Otherwise, run these commands on the host. Use the same `CONNIE_HOME` you used to start Connie. Only the first command is needed to chat with the Router. The Daemon checks again periodically.

```sh
HOME="$CONNIE_HOME/router-home" CODEX_HOME="$CONNIE_HOME/router-home" codex login
HOME="$CONNIE_HOME/worker-home" CODEX_HOME="$CONNIE_HOME/worker-home" codex login
```

</details>

<details>
<summary>Install manually from a release</summary>

The manual examples use `~/.connie-preview` and the [default workbench URL](http://localhost:8787/workbench/). If the port is busy, replace the last line with `connie up --port 8790`. Run `connie stop` in the same shell to stop that instance.

Use macOS, Linux or a WSL 2 Linux distribution on Windows (amd64 or arm64). Pick a stable version from [Releases](https://github.com/celestialHan/Connie/releases) with `SHA256SUMS.txt` and an archive for your platform. The installer detects your platform and verifies the archive. You don't need Go.

Replace the example `v0.1.0` with a published tag. If no stable `vX.Y.Z` release is available yet, use the source build below.

```sh
export CONNIE_HOME="$HOME/.connie-preview"
export CONNIE_VERSION=v0.1.0
url="https://raw.githubusercontent.com/celestialHan/Connie/$CONNIE_VERSION/scripts/install.sh"
installer=$(curl -q -fsSL --proto '=https' --proto-redir '=https' "$url") &&
  printf '%s\n' "$installer" | sh &&
  export PATH="$CONNIE_HOME/bin/$CONNIE_VERSION:$PATH" &&
  connie up
```

</details>

<details>
<summary>Build from source for development or before the first stable release</summary>

Use Git and Go 1.26.0 or later. Running the workbench requires no separate Node.js or database installation.

```sh
export CONNIE_HOME="$HOME/.connie-preview"
git clone https://github.com/celestialHan/Connie.git &&
  cd Connie &&
  mkdir -p tmp/bin &&
  CGO_ENABLED=0 go build -mod=readonly -trimpath -o tmp/bin/connie ./cmd/connie &&
  export PATH="$PWD/tmp/bin:$PATH" &&
  connie up
```

</details>

## Example

We used Connie to review this README. With two sessions attached, we sent one request to the Router.

> Check the README for broken links and compare the installation commands in the Chinese and English editions.

The Router split the work between two Workers. One found two links pointing to deleted headings. The other confirmed that the sign-in, package installation and source build commands matched across languages and passed shell syntax checks. The Router brought both reports back to the original conversation and listed the files and links to fix.

![Connie workbench showing the request, two Worker reports and the Router’s findings](docs/readme-demo.jpg)

*This local demo used the documents before the fixes. Scripts simulated the agents. Connie handled task dispatch, claims, reporting and display.*

## Attach a session

| 1. Click **+** next to **Worker** in the sidebar | 2. Choose **Codex**, select one or more sessions and click **接入项目** (Join project) |
| :---: | :---: |
| ![The plus button beside Worker in the member list](docs/readme-attach-entry.jpg) | ![The session picker with Link check and Installation check selected](docs/readme-attach-sessions.jpg) |

Alternatively, run this command from the existing session's working directory, replacing `SPACE_ID` with your project's ID.

```sh
connie attach --space SPACE_ID --name "Link check" --json
```

Keep the returned `session_id`. Check messages with `connie inbox --session CS_ID` and claim assigned tasks before starting work. Joining does not expand the session's local permissions. See the [Worker command reference](skills/collab/references/worker.md).

## Workbench approvals

Codex sign-in lets an agent run tasks. Google sign-in identifies the instance owner. Approving managed Worker launches, enabling automatic launch approval and granting sandbox exceptions require the signed-in owner. Without Google sign-in you can still inspect requests, reject them and revoke grants.

<details>
<summary>Set up Google sign-in and manage access</summary>

1. Add the exact workbench origin, such as `http://localhost:8787`, to your Google web client's authorized JavaScript origins. Match the port you use.
2. Run `connie stop`. Save the following as `$CONNIE_HOME/config/google.json` with mode `0600`. Replace the examples with your public client ID and owner account. Never include a client secret.
3. Run `connie up` and sign in with the designated account. You may use a Google subject ID in `owner_sub` instead of `owner_gmail`. Set exactly one.

```json
{
  "client_id": "YOUR_CLIENT_ID.apps.googleusercontent.com",
  "owner_gmail": "your-account@gmail.com"
}
```

Workbench sessions last 30 days and renew on foreground use. Sign out in Settings → Workbench account. Automatic launch approval stays enabled for the project until explicitly disabled, even after sign-out. See [approval scope](docs/security.md#授权的范围与期限).

Under Settings → Codex Environment, choose separately for each role whether to reuse local file credentials, preferences, instructions, skills and MCP services. The source is the Daemon's startup `CODEX_HOME`, defaulting to `~/.codex`. Links are writable in both directions. MCP services can run local programs. Changes affect every project on the instance and may require restarting existing processes. Read the [profile sharing notes](docs/security.md#codex-环境继承) before enabling access.

</details>

## Team setup

The Server records membership, task ownership and approvals. Each Daemon connects outbound, manages local agents and reports results. Project messages and reports pass through the Server. Use trusted machines and keep the workbench and local management endpoints on loopback.

<details>
<summary>Pair a workbench with a device on a standalone deployment</summary>

On a single machine, `connie up` handles pairing. A standalone workbench currently supports one owner and one designated management device. Set the Server's `--workbench-home` to a private directory and configure Google sign-in there. Expose only the collaboration API to remote Daemons through an HTTPS reverse proxy with WebSocket upgrade support.

Create `config/workbench-device.json` under both the Server's private directory and the Daemon's `CONNIE_HOME`. Use directory mode `0700` and file mode `0600`. Both files must specify the same registered Daemon ID owned by `local-user`, the exact Server origin used by the Daemon and a dedicated random 32-byte key encoded as 64 hex digits.

```json
{
  "daemon_id": "YOUR_DAEMON_ID",
  "origin": "https://server.example.org",
  "key": "REPLACE_WITH_64_RANDOM_HEX_DIGITS",
  "google": true,
  "allow": []
}
```

On the device only, opt into `sessions` (discovery and attachment), `approvals` (including sandbox exceptions) or `codex` (including personal history and configuration management). Review [device authorization](docs/security.md#设备授权) before granting access.

</details>

### Feishu

<details>
<summary>Connect a Feishu group to the Router</summary>

1. Enable a bot for your Feishu app. Grant permissions to receive mentions, reply and read quoted messages. Get the [bot ID](https://open.feishu.cn/document/client-docs/bot-v3/bot-overview) and [tenant key](https://open.feishu.cn/document/server-docs/api-call-guide/calling-process/get-access-token?lang=zh-CN).
2. Register the bot in `$CONNIE_HOME/config/feishu-bots.json` with mode `0600`. For a standalone Server, set `--im-config-dir`.
3. Start the Server, bind the group in the project's Settings → IM and authorize members using this app's `open_id` values. A bot can serve several projects.
4. Once connected, [subscribe to events](https://open.feishu.cn/document/ukTMukTMukTM/uYDNxYjL2QTM24iN0EjN/event-subscription-configure-), select `im.message.receive_v1` and publish the app. Add the bot to the group. Ask an authorized member to mention it and verify the reply in the original thread.

```json
[
  {
    "name": "Connie",
    "app_id": "cli_YOUR_APP_ID",
    "app_secret": "YOUR_APP_SECRET",
    "bot_open_id": "ou_YOUR_BOT_ID",
    "tenant_key": "YOUR_TENANT_KEY"
  }
]
```

</details>

## Troubleshooting

| Symptom | First check |
| --- | --- |
| Workbench unreachable | Run `connie status` to check the URL and both processes. |
| Codex not found | Set `CONNIE_CODEX_BIN` to the executable's absolute path before startup. |
| Welcome message but no reply | Check the Router profile's login, then inspect `connie logs --component daemon --tail 50` for capability or session recovery errors. |
| Worker request still pending | Check the approval card in the Router conversation, owner sign-in and request expiry. |
| Reply visible only in the workbench | Check the Feishu binding, member IDs and [delivery logs](internal/infra/slogx/LOGGING.md#im). |
| Local storage errors | Run `connie doctor` with the correct `CONNIE_HOME`. |

Stop the current instance with `connie stop`. Before upgrading, stop the old processes and run `connie up` with the new binary. Use separate directories and ports for concurrent instances. See [instance administration](skills/collab/references/instance.md).

## Design and development

- [Product design](docs/product-design.md) · [Architecture](docs/architecture.md) · [Recovery and delivery](docs/reliability.md) (in Chinese)
- [Contributor guide](AGENTS.md) · [Test commands](package.json) · [Lint guide](.github/lint/README.md)
- [Report a vulnerability privately](SECURITY.md) · [MIT license](LICENSE) · [Third-party notices](THIRD_PARTY_NOTICES.txt)
