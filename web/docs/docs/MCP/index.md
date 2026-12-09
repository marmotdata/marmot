---
sidebar_position: 3
title: MCP server
description: Connect Claude Code, Claude Desktop, Cursor, Cline or LibreChat to Marmot's built-in MCP server so an assistant can search the catalog, trace lineage, look up owners and glossary terms and read your company's knowledge.
---

import Tabs from '@theme/Tabs';
import TabItem from '@theme/TabItem';

# MCP server

Marmot has a built-in [Model Context Protocol](https://modelcontextprotocol.io) server at `https://<your-marmot-server>/api/v1/mcp`. Point an AI assistant at it and the assistant can search your catalog, trace lineage, look up owners and glossary terms and read the [knowledge](../knowledge.md) your company has written down, with the same permissions as the identity it signs in with.

## Before you start

- You have a Marmot API key. Create one under **Account → API keys**, or use a [service account's key](#use-a-service-account) for an agent that runs on its own.
- You know your Marmot server's address. On [Marmot Cloud](../Cloud/instances.md) it's `https://<instance>.marmotdata.cloud`.

## Connect a client

Add Marmot to your client's MCP configuration:

<Tabs groupId="mcp-client" queryString="client">
<TabItem value="claude-code" label="Claude Code" default>

Add this to `~/.claude.json` for every project, or to `.mcp.json` in a project's root for that project only:

```json
{
  "mcpServers": {
    "marmot": {
      "type": "http",
      "url": "https://<your-marmot-server>/api/v1/mcp",
      "headers": {
        "X-API-Key": "<api-key>"
      }
    }
  }
}
```

If you've signed in with `marmot login`, you can send `"Authorization": "Bearer <token>"` instead of `X-API-Key`. Claude Code asks you to approve a project's servers the first time it uses them.

</TabItem>
<TabItem value="claude-desktop" label="Claude Desktop">

Edit the configuration file for your platform:

- **macOS**: `~/Library/Application Support/Claude/claude_desktop_config.json`
- **Windows**: `%APPDATA%\Claude\claude_desktop_config.json`
- **Linux**: `~/.config/Claude/claude_desktop_config.json`

```json
{
  "mcpServers": {
    "marmot": {
      "command": "npx",
      "args": [
        "-y",
        "mcp-remote",
        "https://<your-marmot-server>/api/v1/mcp",
        "--header",
        "X-API-Key:<api-key>"
      ]
    }
  }
}
```

For a server on plain HTTP, such as a local one, add `--allow-http` to `args`.

</TabItem>
<TabItem value="cursor" label="Cursor">

Add this to `~/.cursor/mcp.json` for every project, or to `.cursor/mcp.json` in a project's root for that project only:

```json
{
  "mcpServers": {
    "marmot": {
      "url": "https://<your-marmot-server>/api/v1/mcp",
      "headers": {
        "X-API-Key": "<api-key>"
      }
    }
  }
}
```

To keep the key out of the file, use `${env:MARMOT_API_KEY}` in its place.

</TabItem>
<TabItem value="cline" label="Cline">

In VS Code, open Cline, select the **MCP Servers** icon, then **Configure MCP Servers**, and add Marmot to `cline_mcp_settings.json`:

```json
{
  "mcpServers": {
    "marmot": {
      "url": "https://<your-marmot-server>/api/v1/mcp",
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
    url: https://<your-marmot-server>/api/v1/mcp
    headers:
      X-API-Key: <api-key>
    timeout: 30000
```

To keep the key out of the file, use `${MARMOT_API_KEY}` in its place.

</TabItem>
</Tabs>

Then ask the assistant something only your catalog knows, such as "who owns the orders table?". It should answer with a real owner and the asset it found.

## Use a service account

An assistant that signs in with your API key has your permissions. An agent that runs on its own should have its own identity instead, so you can limit what it reaches and see what it did:

1. Under **Settings → Service accounts**, select **Create service account**.
2. Give it a role with `assets:view`, `glossary:view` and `teams:view`.
3. Create an API key for it and put that key in the client configuration.

## Hosted clients

Clients can also sign in with OAuth instead of an API key. The client registers itself with Marmot and completes a browser sign-in, so there's nothing to set up for clients running on your own machine.

A client running on your machine must register a plain loopback redirect URI, such as `http://127.0.0.1:33418/callback`, with no user name or fragment in it. Registration is limited per address only when `rate_limit` is enabled; with it off, the default, registrations are unlimited. What they leave behind is bounded instead: Marmot keeps at most 1,000 registered clients that nobody has signed in with or is signing in with, and a new registration removes the oldest of those to make room. A client someone has signed in with, or whose sign-in is waiting on the consent screen, is never removed. A client registered and then left alone may have to register again.

A hosted client such as claude.ai calls back to an `https` address, so add its host to the server configuration:

```yaml
auth:
  dcr:
    allowed_redirect_hosts:
      - claude.ai
```

The environment variable `MARMOT_AUTH_DCR_ALLOWED_REDIRECT_HOSTS` takes the same list, separated by commas. Hosts on this list receive sign-in codes for your Marmot server, so only add hosts you trust.

Allowing a client is done by a person signed in to Marmot, on the consent screen. A token Marmot issued to a client, including one from the token exchange at `/oauth/token`, can't be used to allow another client, or to create API keys, service account keys, users, invites or passwords. Allow approves exactly the request the screen shows: if another sign-in starts in the same browser while the screen is open, Marmot shows that request instead and waits for you to decide again.

Each person sees the clients they've allowed under **Account → Connected apps**. **Revoke** signs one out straight away, including any sign-in code it was given and hasn't used yet.

## Tools

The server gives an assistant these tools:

| Tool | What it answers |
| --- | --- |
| `search` | Searches assets, knowledge entries, glossary terms, data products and teams by words, kind, type, provider, tag or owner. Each result shows its owners, when it changed and whether it's stale, unowned or deprecated |
| `fetch` | Reads anything by the id `search` returned, an MRN, a Marmot URL or an exact name, up to 10 at once. An asset comes with its owners, documentation pages, schema, lineage, data products and the knowledge that applies to it |
| `get_lineage` | What feeds an asset and what depends on it, nearest first, with the edges between them |
| `search_knowledge` | Finds policies, decisions, runbooks, incidents, guides, references, facts, brand voice, writing styles and design systems by words or kind, or every entry that applies to a repository, service or table |
| `read_knowledge` | Reads one knowledge entry in full: status, owners, details, what it covers and its write-up |
| `create_knowledge` | Saves something to knowledge as a draft, after showing a preview the user approves |
| `update_entity` | Changes an asset's summary, tags, owners or glossary terms, or a term's definition, after showing a preview the user approves. Owners and terms are given by name |
| `list_queryable_sources`, `query_data` | Runs a read-only SQL statement against a source whose pipeline is set up to answer queries; see [data queries](../data-queries.md) |
| `get_my_attention` | What needs the person: knowledge they or their teams own that's due a review or in draft, and failed pipelines they or their teams own |
| `get_runs` | Pipeline runs, newest first, for one pipeline or one status, with why each failed run failed. Listed for identities with `ingestion:view`; hosts, addresses and connection settings in errors are shown only to identities with `ingestion:manage` |
| `get_my_assets` | What the person and their teams own |
| `get_stale_assets` | Assets whose pipeline has stopped refreshing them, with when each was last refreshed |
| `get_recent_items` | What the person opened most recently in Marmot |
| `get_catalog_metrics` | How many assets there are by type and provider, how many have an owner and which are viewed most. Listed for identities with `metrics:view` |
| `discover_link` | A link to Discover with filters or a query, and how many things it lists |

Lists come back with each item's name linked to its page in Marmot, and a long list ends with a link to see it all in Discover. A `query_data` answer ends with a link that opens the statement in Query.

Text from the catalog, such as summaries, descriptions, documentation pages, definitions and knowledge write-ups, comes back as a Markdown quote, names and other single values stay on one line, and a name in a suggested next call is shown in quotes, so nothing written into the catalog can look like the server's own headings or suggested next calls. Characters nobody can see, such as zero-width, bidirectional and Unicode tag characters, are removed from every answer, except a zero-width joiner or non-joiner inside an emoji or a word in a script that uses them, such as Arabic or Devanagari.

`search` and `fetch` also return structured results in the shape ChatGPT's company knowledge expects, so the same server works there.

Older tools stay available for integrations built on them: `discover_data`, `find_ownership`, `lookup_term`, `explore_data_products`, `explore_teams`, `trace_lineage`, and for writers `update_documentation`, `manage_tags` and `manage_owners`. Their descriptions point assistants to the newer tools, and they'll be removed in a later release.

The tools that change the catalog are only listed for identities with `assets:manage`. Each one shows a preview and changes nothing until it's called again with the preview's `preview_id`, which works only for the same change, by the same identity, within 30 minutes and while the entity is unchanged. An identity without `assets:manage` still gets every read tool. Looking people up by username or ID, or filtering by a person as owner, needs one of `users:view`, `assets:manage`, `glossary:manage`, `teams:manage` or `ingestion:manage`, as the user and owner searches in the API do.

The server also sends connected clients short instructions on which tool fits which question. They tell an assistant to check `search_knowledge` before it writes docs, copy, UI or code for your company, and to name the entries it relied on. An assistant that can save may offer once to save something worth keeping, and saves only after the user approves the preview. Entries saved this way start as drafts, and text that looks like a password or key is refused. Most clients pass these instructions to the model without any setup.

## Next steps

- [Knowledge](../knowledge.md): write down the policies and styles an assistant should follow.
- [Skills](skills.md): teach an agent the Marmot CLI and API as well.
- [Marmot for agents](../Agents/index.md): build your own agent on the catalog with LangChain or the Claude Agent SDK.
