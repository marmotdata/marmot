---
title: Connect an AI client
description: Add Marmot's MCP server to Claude, Claude Code, Cursor, VS Code, Codex, goose, Kiro, LM Studio, Cline or LibreChat, sign in or use a service account's API key, and check that the client can read your catalog.
---

import Tabs from '@theme/Tabs';
import TabItem from '@theme/TabItem';
import { ThemedImg } from '@site/src/components/ThemedImg';

# Connect an AI client

Add Marmot to an AI client so it can search your catalog, trace lineage and look up owners and glossary terms. The client always connects to Marmot's [MCP server](index.md) over HTTPS, and Marmot never connects to the client. A client on your own machine connects from there; a hosted client such as claude.ai connects from its provider's cloud, so Marmot must be reachable from the internet.

## Before you start

- Marmot is served over HTTPS at the address people use, such as `https://marmot.example.com`.
- `server.root_url` is set to that address in the [configuration](../Configure/index.md). Clients find Marmot's sign-in from it, so without it a client gets `401` and never opens a sign-in. A client on the machine Marmot runs on needs neither: connect it to `http://127.0.0.1:8080/api/v1/mcp`.
- Your role has `assets:view`, `glossary:view` and `teams:view`. The built-in `user` role has all three.

The MCP endpoint is your Marmot address followed by `/api/v1/mcp`.

## Add Marmot from Home

1. On **Home**, select **Connect to Marmot** and open the **Agent** tab.
2. Choose your client and select its button, such as **Add to Cursor**. Claude Code has a command to run instead.
3. Confirm the server in the client, then sign in to Marmot when it asks and select **Allow access**.

| Client | Button | Where |
| --- | --- | --- |
| Claude, on the web, desktop and mobile | **Add to Claude** | **Claude**, once an admin [allows claude.ai](#allow-a-hosted-client) and Marmot has a public `https` address |
| Cursor | **Add to Cursor** | **Cursor** |
| VS Code | **Add to VS Code** | **VS Code** |
| goose, Kiro, LM Studio and VS Code Insiders | **Add to** and the client's name | **Other clients** |

A button hands the client Marmot's name and MCP address, never a key. If nothing opens, the client may not be installed on this machine. Open **If it doesn't work** under the button for the address or configuration to add yourself.

This is the **Agent** tab with **Cursor** chosen:

<ThemedImg
  lightSrc="/img/connect-client-cursor-light.png"
  darkSrc="/img/connect-client-cursor-dark.png"
  alt="Connect to Marmot on the Agent tab with Cursor chosen: an Add to Cursor button, a line saying to sign in to Marmot when asked, the closed folds If it doesn't work and Other clients, the MCP endpoint and the Streamable HTTP transport"
  size="dialog"
/>

## Choose how the client signs in

A client can sign in as you or use an API key:

| Method | Acts as | Use it for |
| --- | --- | --- |
| Sign in | You, with your roles. The client opens Marmot in your browser and you select **Allow access** | Your own client on your own machine |
| A service account's API key | The [service account](#use-a-service-account-for-a-shared-agent), with its roles | An agent that runs on its own or that several people share, so its activity is recorded under its own name |
| A personal API key | You, with your roles | A client that can't sign in. Create one on your [account page](../Configure/account.md#create-a-personal-api-key) |

Marmot reads an API key from the `X-API-Key` header, or from `Authorization: Bearer <api-key>` for clients that can only send a bearer token.

## Configure a client yourself

Every example uses `https://marmot.example.com`; replace it with your Marmot address. Where a key is needed, `<api-key>` is a service account or personal API key, and the examples read it from `MARMOT_API_KEY` where the client supports that.

<Tabs groupId="mcp-client" queryString>
<TabItem value="claude-code" label="Claude Code" default>

Add the server:

```bash
claude mcp add --transport http marmot \
  https://marmot.example.com/api/v1/mcp
```

Then run `/mcp` in Claude Code, choose Marmot and select **Authenticate** to sign in. Add `--scope user` to use Marmot in every project, or `--scope project` to share it through the project's `.mcp.json`.

To use an API key instead of signing in:

```bash
claude mcp add --transport http marmot \
  https://marmot.example.com/api/v1/mcp \
  --header "X-API-Key: ${MARMOT_API_KEY}"
```

See [MCP in Claude Code](https://code.claude.com/docs/en/mcp).

</TabItem>
<TabItem value="claude-desktop" label="Claude Desktop">

Claude Desktop can use a custom connector added to your Claude account, as in the **claude.ai** tab. The connector reaches Marmot from Anthropic's cloud.

When Marmot isn't reachable from the internet, run a local bridge instead. Edit the configuration file for your platform:

- **macOS**: `~/Library/Application Support/Claude/claude_desktop_config.json`
- **Windows**: `%APPDATA%\Claude\claude_desktop_config.json`
- **Linux**: `~/.config/Claude/claude_desktop_config.json`

Add Marmot with an API key:

```json
{
  "mcpServers": {
    "marmot": {
      "command": "npx",
      "args": [
        "-y",
        "mcp-remote",
        "https://marmot.example.com/api/v1/mcp",
        "--header",
        "X-API-Key:<api-key>"
      ]
    }
  }
}
```

For a server on plain HTTP, such as a local one, add `--allow-http` to `args`.

</TabItem>
<TabItem value="claude-ai" label="claude.ai">

claude.ai connects from Anthropic's cloud, so Marmot must be reachable from the internet over HTTPS on port 443. An admin first [allows claude.ai](#allow-a-hosted-client) as a sign-in redirect.

1. On **Home**, select **Connect to Marmot**, **Claude** and **Add to Claude**, then confirm the name and address. Or add a custom connector in claude.ai yourself, following [Claude's guide to custom connectors](https://support.claude.com/en/articles/11175166-getting-started-with-custom-connectors-using-remote-mcp). On Team and Enterprise plans, an owner adds it for the organisation and members connect to it.
2. If you add it yourself, paste the MCP endpoint, `https://marmot.example.com/api/v1/mcp`.
3. Choose OAuth with automatic registration (DCR). Marmot doesn't accept client metadata documents.
4. Sign in to Marmot when asked and select **Allow access**.

To use an API key instead, choose API key sign-in and send it as the custom header `X-API-Key`, or as `Authorization: Bearer`.

</TabItem>
<TabItem value="cursor" label="Cursor">

Add this to `~/.cursor/mcp.json` for every project, or to `.cursor/mcp.json` in a project's root for that project only:

```json
{
  "mcpServers": {
    "marmot": {
      "url": "https://marmot.example.com/api/v1/mcp"
    }
  }
}
```

Cursor then asks you to sign in to Marmot. It can return through its own website instead of your machine; if Marmot refuses that sign-in, an admin [allows `www.cursor.com`](#allow-a-hosted-client).

To use an API key instead of signing in, send it as a header:

```json
{
  "mcpServers": {
    "marmot": {
      "url": "https://marmot.example.com/api/v1/mcp",
      "headers": {
        "X-API-Key": "${env:MARMOT_API_KEY}"
      }
    }
  }
}
```

`${env:MARMOT_API_KEY}` keeps the key out of the file.

</TabItem>
<TabItem value="vscode" label="VS Code">

In VS Code, run **MCP: Add Server** from the Command Palette, choose HTTP and enter `https://marmot.example.com/api/v1/mcp`. When VS Code offers to authenticate the server, sign in to Marmot and select **Allow access**.

To send an API key instead, add an `X-API-Key` header to the server's configuration. See [MCP servers in VS Code](https://code.visualstudio.com/docs/copilot/customization/mcp-servers) for where the configuration lives and how to keep the key out of it.

</TabItem>
<TabItem value="codex" label="Codex">

Add Marmot to `~/.codex/config.toml`:

```toml
[mcp_servers.marmot]
url = "https://marmot.example.com/api/v1/mcp"
```

Sign in:

```bash
codex mcp login marmot
```

To use an API key instead, add `bearer_token_env_var = "MARMOT_API_KEY"` to the same table. Codex sends the key as a bearer token, which Marmot accepts. See [MCP in Codex](https://developers.openai.com/codex/mcp).

</TabItem>
<TabItem value="cline" label="Cline">

In VS Code, open Cline, select the **MCP Servers** icon, then **Configure MCP Servers**, and add Marmot to `cline_mcp_settings.json`:

```json
{
  "mcpServers": {
    "marmot": {
      "url": "https://marmot.example.com/api/v1/mcp",
      "headers": {
        "X-API-Key": "<api-key>"
      }
    }
  }
}
```

</TabItem>
<TabItem value="librechat" label="LibreChat">

Add Marmot to `librechat.yaml`:

```yaml
mcpServers:
  marmot:
    type: streamable-http
    url: https://marmot.example.com/api/v1/mcp
    headers:
      X-API-Key: ${MARMOT_API_KEY}
    timeout: 30000
```

</TabItem>
</Tabs>

Each person sees the clients they've signed in under **Account → Connected apps**, where **Revoke** signs one out straight away.

## Allow a hosted client

A client on your machine signs in through a plain loopback address such as `http://127.0.0.1:33418/callback`, with no user name or fragment, which Marmot accepts without setup. Cursor and VS Code also list addresses on their own websites, and Cursor one that opens its app. Marmot registers these clients with their loopback address and leaves the others out, so it never sends a sign-in code there.

A hosted client such as claude.ai returns to an `https` address on its own host, so an admin adds that host to the server configuration:

```yaml
auth:
  dcr:
    allowed_redirect_hosts:
      - claude.ai
```

`MARMOT_AUTH_DCR_ALLOWED_REDIRECT_HOSTS` takes the same list, separated by commas. Hosts on the list receive sign-in codes for your Marmot, so add only hosts you trust.

## Registration and consent

A client that signs in registers itself with Marmot first. Registration is limited per address only when `rate_limit` is enabled; with it off, the default, registrations are unlimited. Marmot keeps at most 1,000 registered clients that nobody has signed in with or is signing in with, and a new registration removes the oldest of those. A client someone has signed in with, or whose sign-in is waiting on the consent screen, is never removed, and a client registered and then left alone may have to register again.

A person signed in to Marmot allows a client on the consent screen. **Allow access** approves exactly the request the screen shows: if another sign-in starts in the same browser while the screen is open, Marmot shows that request instead and waits for you to decide again. A token Marmot issued to a client, including one from the token exchange at `/oauth/token`, can't allow another client or create API keys, service account keys, users, invites or passwords.

Each person sees the clients they've allowed under **Account → Connected apps**. **Revoke** signs one out straight away, including any sign-in code it hasn't used yet.

## Use a service account for a shared agent

An agent that uses your key or your sign-in has your permissions. Give a shared or headless agent its own identity, so you can limit what it reaches and see what it did:

1. Under **Settings → Service accounts**, select **Create service account**, such as `support-triage-agent`.
2. Give it a role with `assets:view`, `glossary:view` and `teams:view`. Add `assets:manage` only if the agent should change the catalog.
3. Open the account, select **Create API key** and copy the key. Marmot shows it once.
4. Put the key in the client's configuration in place of `<api-key>`.

[Service accounts](../Configure/access-control.md#service-accounts) covers keys, rotation and expiry.

## Check that it worked

Ask the client something only your catalog knows:

```text
What tables do we have about orders?
```

It should call Marmot's `search` tool and answer with real assets from your catalog, each linked to its page in Marmot. If it answers from general knowledge instead, check that the client lists Marmot's tools, such as `search` and `fetch`.

## Troubleshooting

| What you see | What to do |
| --- | --- |
| `401` with `Invalid API key` | The key is wrong, expired or revoked. Create a new one and update the client. |
| `401` with `Authentication required`, and the client never opens a sign-in | Set `server.root_url` to Marmot's address, or give the client an API key. |
| `401` with `User account is inactive` | The account the key or sign-in belongs to is deactivated. Ask an admin to reactivate it, or use a service account. |
| `403` with `Permission denied` | The identity lacks `assets:view`, `glossary:view` or `teams:view`. Grant a role that has all three; see [users, roles and access](../Configure/access-control.md). |
| `invalid_redirect_uri` with `redirect_uris must be loopback http URLs ... or https URLs on a host listed in auth.dcr.allowed_redirect_hosts` | The client returns to a host Marmot doesn't allow. For a hosted client, or Cursor returning through its website, [allow its host](#allow-a-hosted-client); otherwise use an API key. |
| The client connects without asking you to sign in, and sees less than you do | [Anonymous access](../Configure/anonymous-access.md) is on, so a client that sends no credentials gets the anonymous role. Sign in or send an API key. |
| `create_knowledge`, `update_entity` or the other tools that change the catalog are missing | They're listed only for identities with `assets:manage`. |
| `get_runs` or `get_catalog_metrics` is missing | They need `ingestion:view` and `metrics:view`. |
| claude.ai can't reach Marmot | Marmot must be served on the internet over HTTPS on port 443. Otherwise use a client on your own machine. |
| **Claude** shows no button | Marmot isn't at a public `https` address, or an admin hasn't [allowed claude.ai](#allow-a-hosted-client). |

## Next steps

- [MCP server](index.md): every tool the server offers and how it handles text from the catalog.
- [Knowledge](../knowledge.md): write down the policies and styles an assistant should follow.
- [Skills](skills.md): teach the agent the Marmot CLI and API as well.
