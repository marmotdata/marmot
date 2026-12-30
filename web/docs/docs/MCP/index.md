---
sidebar_position: 3
title: MCP server
description: How Marmot's built-in MCP server lets an assistant search the catalog, trace lineage, look up owners and glossary terms and read your company's knowledge.
---

# MCP server

Marmot has a built-in [Model Context Protocol](https://modelcontextprotocol.io) server at `https://<your-marmot-server>/api/v1/mcp`. Point an AI assistant at it and the assistant can search your catalog, trace lineage, look up owners and glossary terms and read the [knowledge](../knowledge.md) your company has written down, with the same permissions as the identity it signs in with.

## Connect a client

[Connect an AI client](connect-a-client.md) has the setup for Claude Code, Claude Desktop, claude.ai, Cursor, VS Code, Codex, Cline and LibreChat, signing in or using a service account's API key, and troubleshooting.

## Hosted clients

A client can sign in as you instead of using an API key, and a hosted client such as claude.ai needs its host allowed first. [Allow a hosted client](connect-a-client.md#allow-a-hosted-client) and [Registration and consent](connect-a-client.md#registration-and-consent) cover both.

## Tools

The server gives an assistant these tools:

| Tool | What it answers |
| --- | --- |
| `search` | Searches assets, knowledge entries, glossary terms, data products and teams by words, kind, type, provider, tag or owner. Each result shows its owners, when it changed and whether it's stale, unowned or deprecated |
| `fetch` | Reads anything by the id `search` returned, an MRN, a Marmot URL or an exact name, up to 10 at once. An asset comes with its owners, documentation pages, the text its source holds, schema, lineage, data products and the knowledge that applies to it |
| `get_lineage` | What feeds an asset and what it feeds, nearest first, with containment and foreign keys listed apart |
| `answer` | Counts for one asset: what stops if it does, what it is part of and needs, where it is changed and what waits for it when it is installed. It says what it doesn't know and counts only what you may see |
| `search_knowledge` | Finds policies, decisions, runbooks, incidents, guides, references, facts, brand voice, writing styles and design systems by words or kind, or every entry that applies to a repository, service or table |
| `read_knowledge` | Reads one knowledge entry in full: status, owners, details, what it covers, its write-up and the text its source holds |
| `create_knowledge` | Saves something to knowledge as a draft, after showing a preview the user approves |
| `update_entity` | Changes an asset's summary, tags, owners or glossary terms, or a term's definition, after showing a preview the user approves. Owners and terms are given by name |
| `list_queryable_sources`, `query_data` | Runs a read-only SQL statement against a source whose pipeline is set up to answer queries; see [data queries](../data-queries.md) |
| `find_actions`, `describe_action` | What a pipeline's plugin can read or change, such as a task's log or a workload's replicas, with each tool's risk and settings. Listed for identities with `tool:use` and `assets:view` |
| `run_action` | Runs a plugin's read, or asks for a change, which then waits for [approval in Marmot](#changes-to-your-systems) |
| `get_my_attention` | What needs the person: knowledge they or their teams own that's due a review or in draft, and failed pipelines they or their teams own |
| `get_runs` | Pipeline runs, newest first, for one pipeline or one status, with why each failed run failed. Listed for identities with `ingestion:view`; hosts, addresses and connection settings in errors are shown only to identities with `ingestion:manage` |
| `get_my_assets` | What the person and their teams own |
| `get_stale_assets` | Assets whose pipeline has stopped refreshing them, with when each was last refreshed |
| `get_recent_items` | What the person opened most recently in Marmot |
| `get_catalog_metrics` | How many assets there are by type and provider, how many have an owner and which are viewed most. Listed for identities with `metrics:view` |
| `get_task_overview`, `list_tasks`, `list_task_runs`, `list_task_proposals` | What the [agents Marmot runs](../create-an-agent.md) are doing: which there are, how their runs went, and the changes they asked for with a link to approve each. Listed for identities with `tasks:view`, and what a run found is shown only to [those who may read it](../agent-access.md#who-can-see-it-and-change-it) |
| `discover_link` | A link to Discover with filters or a query, and how many things it lists |

Lists come back with each item's name linked to its page in Marmot, and a long list ends with a link to see it all in Discover. A `query_data` answer ends with a link that opens the statement in Query. When a query fails, the answer lists the columns of the tables it names, or tables with a similar name. A name that several tables share is answered with all of them.

Where a source declares a table's keys, the asset and a `query_data` answer that reads it say what one row is and what its columns point to. Where it declares every value a column may hold, in an enum or a constraint, they list those, except for a column that's marked or recognized as sensitive. They also carry the descriptions and glossary terms people gave its columns and, for a source whose [tables Marmot checks](../data-queries.md#tables-marmot-checks-by-itself), which values a category column had and how much of a column was empty, with the day that was counted.

Text from the catalog, such as summaries, descriptions, documentation pages, definitions and knowledge write-ups, comes back as a Markdown quote, names and other single values stay on one line, and a name in a suggested next call is shown in quotes, so nothing written into the catalog can look like the server's own headings or suggested next calls. Characters nobody can see, such as zero-width, bidirectional and Unicode tag characters, are removed from every answer, except a zero-width joiner or non-joiner inside an emoji or a word in a script that uses them, such as Arabic or Devanagari.

`search` and `fetch` also return structured results in the shape ChatGPT's company knowledge expects, so the same server works there.

Older tools stay available for integrations built on them: `discover_data`, `find_ownership`, `lookup_term`, `explore_data_products`, `explore_teams`, `trace_lineage`, and for writers `update_documentation`, `manage_tags` and `manage_owners`. Their descriptions point assistants to the newer tools, and they'll be removed in a later release.

The tools that change the catalog are only listed for identities with `assets:manage`. Each one shows a preview and changes nothing until it's called again with the preview's `preview_id`, which works only for the same change, by the same identity, within 30 minutes and while the entity is unchanged. An identity without `assets:manage` still gets every read tool. Looking people up by username or ID, or filtering by a person as owner, needs one of `users:view`, `assets:manage`, `glossary:manage`, `teams:manage` or `ingestion:manage`, as the user and owner searches in the API do.

The server also sends connected clients short instructions on which tool fits which question. They tell an assistant to check `search_knowledge` before it writes docs, copy, UI or code for your company, and to name the entries it relied on. An assistant that can save may offer once to save something worth keeping, and saves only after the user approves the preview. Entries saved this way start as drafts, and text that holds a key, or an address with a password in it, is refused. Most clients pass these instructions to the model without any setup.

## Text from your sources

`fetch` and `read_knowledge` give the text a plugin brought, such as a wiki page, an issue or a README, with its link and when it was last read. A long text comes in parts, and each answer says how to read on.

They read the text of these plugins, which leave out what only some people may see at the source:

- **Wikis and documents**: Atlassian (Confluence), Dropbox, Markdown and Outline
- **Code and issues**: Atlassian (Jira), Gitea, GitHub and Linear
- **Work and support**: Asana, Discourse, Freshdesk, monday.com, Trello and Zendesk

From Confluence, Jira, Dropbox and Trello only the texts are read that the source itself opens to everyone, such as a page in a space that all Confluence users may view. If the pipeline's account sees only what everyone may, turn on `include_limited` in the pipeline to open them all.

For any other plugin the answer says that Marmot stores the text and can't tell who may see it, and gives the link to open it at the source. Its text isn't searched either. The same rule holds for Ask Marmot and for agents. Text added to an asset through the API is read, and the text of an asset marked as sensitive is not.

After an upgrade, update your plugins and run your pipelines once. Until then these texts stay closed, as a plugin has to say of each text that it isn't limited. If its login may not see who can open a page, the answer names the right it needs.

## Changes to your systems

When a pipeline has [plugin tools](../plugin-tools.md) switched on, an assistant can use them on the system behind it. A read answers straight away. A change waits, unless it is one that [runs without approval](../Configure/plugin-tools.md#let-small-changes-run-without-approval) or was [approved in advance](../approve-changes.md#approve-in-advance): the assistant gets the plan, what depends on the target, whether the change can be undone and a link to give you.

Open the link, check the change and select **Approve**. Only a person signed in to Marmot can approve, so no MCP tool does it and neither does an API key. The assistant can look up afterwards how the change went. [Approving changes](../approve-changes.md) covers who may approve and what each state means.

Each person or service account can make 20 reads in a burst, then 30 a minute, and ask for 5 changes in a burst, then 5 a minute. Every read and request is logged. If the assistant says a plugin runs its tools only for agents, [have an agent do it](../plugin-tools.md#ask-through-an-agent).

## Next steps

- [Connect an AI client](connect-a-client.md): add Marmot to Claude, Cursor, VS Code or Codex.
- [Knowledge](../knowledge.md): write down the policies and styles an assistant should follow.
- [Skills](skills.md): teach an agent the Marmot CLI and API as well.
- [Marmot for agents](../Agents/index.md): build your own agent on the catalog with LangChain or the Claude Agent SDK.
