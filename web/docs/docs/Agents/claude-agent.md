---
sidebar_position: 3
---

# Claude Agent SDK

The Claude Agent SDK integration ships in the Python and TypeScript SDKs. It has two halves:

import { Tabs, TabPanel } from '@site/src/components/Steps';

1. The **Marmot MCP server** (built into your Marmot instance at `/api/v1/mcp`) gives the agent catalog tools such as `search`, `fetch`, `get_lineage` and `search_knowledge`. Point the SDK at it with `mcpServers` and those tools appear alongside the agent's own.
2. **`MarmotAgentTracker`** plugs into the SDK's hook system. The first time any hook fires it registers the agent as an asset of type `Agent`, captures every tool output for `mrn://` references and writes one batched lineage call when the session ends.

## Install

<Tabs items={[
{ label: "Python", value: "py", icon: "mdi:language-python" },
{ label: "TypeScript", value: "ts", icon: "mdi:language-typescript" }
]} groupId="lang">

<TabPanel value="py">

```bash
pip install "marmot-sdk[claude-agent]"
```

The `claude-agent` extra adds `claude-agent-sdk`.

</TabPanel>

<TabPanel value="ts">

```bash
pnpm add @marmotdata/sdk @anthropic-ai/claude-agent-sdk
```

`@anthropic-ai/claude-agent-sdk` is loaded only when you import the tracker, so the SDK stays lean for non-agent users.

</TabPanel>

</Tabs>

## Quick start

A minimal agent that searches the catalog, registers itself and writes lineage:

<Tabs items={[
{ label: "Python", value: "py", icon: "mdi:language-python" },
{ label: "TypeScript", value: "ts", icon: "mdi:language-typescript" }
]} groupId="lang">

<TabPanel value="py">

```python
import asyncio
import sys

from claude_agent_sdk import ClaudeAgentOptions, ClaudeSDKClient, ResultMessage, TextBlock

from marmot import AuthenticatedApiClient, mcp_url
from marmot.auth import SecurityScheme, resolve_credential, resolve_host
from marmot.integrations import MarmotCatalog
from marmot.integrations.claude_agent import MarmotAgentTracker

SYSTEM_PROMPT = (
    "You answer questions about an organisation's data using the Marmot catalog. "
    "Always consult the marmot tools; never guess from memory."
)


async def main() -> None:
    host = resolve_host()
    credential = resolve_credential(host)
    client = AuthenticatedApiClient(host, credential)
    tracker = MarmotAgentTracker(
        MarmotCatalog(client),
        name="catalog-explorer",
        model="claude-sonnet-4-5",
        owner="data-eng",
    )

    token = credential.get_token()
    mcp_headers = (
        {"Authorization": f"Bearer {token}"}
        if credential.scheme is SecurityScheme.bearer
        else {"X-API-Key": token}
    )

    options = ClaudeAgentOptions(
        mcp_servers={
            "marmot": {
                "type": "http",
                "url": mcp_url(client),
                "headers": mcp_headers,
            }
        },
        hooks=tracker.hooks(),
        # Keeps out your own settings, hooks, CLAUDE.md files and MCP servers.
        setting_sources=[],
        strict_mcp_config=True,
        system_prompt=SYSTEM_PROMPT,
        # No shell, file or web tools, and only these Marmot tools.
        tools=[],
        permission_mode="dontAsk",
        allowed_tools=[
            "mcp__marmot__search",
            "mcp__marmot__fetch",
            "mcp__marmot__get_lineage",
            "mcp__marmot__answer",
            "mcp__marmot__search_knowledge",
        ],
    )

    async with ClaudeSDKClient(options=options) as agent:
        await agent.query("Find a postgres table about orders and summarise it.")
        async for message in agent.receive_response():
            for block in getattr(message, "content", None) or []:
                if isinstance(block, TextBlock):
                    print(block.text)
            if isinstance(message, ResultMessage) and message.is_error:
                print(f"agent error: {message.errors or message.result}", file=sys.stderr)

    print("agent registered as:", tracker.agent_mrn or "(not yet registered)")


asyncio.run(main())
```

</TabPanel>

<TabPanel value="ts">

```ts
import { Client, resolve } from "@marmotdata/sdk";
import { MarmotAgentTracker } from "@marmotdata/sdk/claude-agent";
import { query } from "@anthropic-ai/claude-agent-sdk";

const { baseUrl, credential } = await resolve({});
const client = new Client({ baseUrl, credential });

const tracker = new MarmotAgentTracker(client, {
  name: "catalog-explorer",
  model: "claude-sonnet-4-5",
  owner: "data-eng",
});

for await (const msg of query({
  prompt: "Find a postgres table about orders and summarise it.",
  options: {
    mcpServers: {
      marmot: {
        type: "http",
        url: `${baseUrl}/api/v1/mcp`,
        headers: { Authorization: `Bearer ${credential.token}` },
      },
    },
    hooks: tracker.hooks(),
    // Keeps out your own settings, hooks, CLAUDE.md files and MCP servers.
    settingSources: [],
    strictMcpConfig: true,
    // No shell, file or web tools, and only these Marmot tools.
    tools: [],
    permissionMode: "dontAsk",
    allowedTools: [
      "mcp__marmot__search",
      "mcp__marmot__fetch",
      "mcp__marmot__get_lineage",
      "mcp__marmot__answer",
      "mcp__marmot__search_knowledge",
    ],
  },
})) {
  // stream messages as you wish
}

console.log("agent registered as:", tracker.agentMrn);
```

</TabPanel>

</Tabs>

Descriptions and documents in the catalog are written by other people, and an agent may follow instructions hidden in them. That is why the example gives it no built-in tools and refuses every Marmot tool that is not in the list.

After the first run the agent appears in Marmot as `type=Agent`, `service=ClaudeAgent`, `name=catalog-explorer`, with lineage edges from every asset it touched.

The key the agent runs with needs `agents:emit` to record its runs and `assets:manage` to register the agent and write lineage. A key with only `agents:emit` still records runs and their tool calls, but adds no lineage edges.

## Catalog tools (via MCP)

The Marmot MCP server exposes the catalog as tools, namespaced `mcp__marmot__*`:

| Tool               | Purpose                                                                                      |
| ------------------ | -------------------------------------------------------------------------------------------- |
| `search`           | Find assets, knowledge, glossary terms, data products and teams by words, kind, tag or owner |
| `fetch`            | Read anything in full by id, MRN, Marmot URL or name: owners, docs, schema, lineage          |
| `get_lineage`      | What feeds an asset and what depends on it                                                   |
| `answer`           | How much stops if an asset does, what it is part of, where it is changed                     |
| `search_knowledge` | The policies, decisions and runbooks that apply to an asset or match a query                 |

See the [MCP server page](../MCP/index.md#tools) for the full list.

Tool responses include MRNs (often inside markdown content blocks). The tracker walks both structured objects and free text for `mrn://` URIs, so lineage is captured automatically.

To allow fewer tools, shorten the list. With `dontAsk`, a tool that is not listed is refused:

<Tabs items={[
{ label: "Python", value: "py", icon: "mdi:language-python" },
{ label: "TypeScript", value: "ts", icon: "mdi:language-typescript" }
]} groupId="lang">

<TabPanel value="py">

```python
options = ClaudeAgentOptions(
    mcp_servers={"marmot": {...}},
    hooks=tracker.hooks(),
    setting_sources=[],
    strict_mcp_config=True,
    system_prompt=SYSTEM_PROMPT,
    tools=[],
    permission_mode="dontAsk",
    allowed_tools=["mcp__marmot__search", "mcp__marmot__fetch"],
)
```

</TabPanel>

<TabPanel value="ts">

```ts
options: {
  mcpServers: { marmot: { ... } },
  hooks: tracker.hooks(),
  settingSources: [],
  strictMcpConfig: true,
  tools: [],
  permissionMode: "dontAsk",
  allowedTools: ["mcp__marmot__search", "mcp__marmot__fetch"],
}
```

</TabPanel>

</Tabs>

## Custom tools

Two ways to attribute lineage from tools you ship as your own MCP server alongside Marmot's.

### MRNs in tool output

If your tool returns objects with `mrn` fields (`{ mrn, ... }` or `{ results: [{ mrn, ... }] }`), or text bodies that mention `mrn://...` URIs, the tracker picks them up on every `PostToolUse` hook. This is the same mechanism that captures MRNs from Marmot's MCP responses.

### Manual `record_source`

Use this when the upstream is only known at runtime, for example a tool that picks one of several tables:

<Tabs items={[
{ label: "Python", value: "py", icon: "mdi:language-python" },
{ label: "TypeScript", value: "ts", icon: "mdi:language-typescript" }
]} groupId="lang">

<TabPanel value="py">

```python
def query_table(table: str, sql: str) -> list[dict]:
    tracker.record_source(f"mrn://asset/table/postgresql/analytics.public.{table}")
    return run_sql(sql)
```

</TabPanel>

<TabPanel value="ts">

```ts
function queryTable(table: string, sql: string) {
  tracker.recordSource(`mrn://asset/table/postgresql/analytics.public.${table}`);
  return runSql(sql);
}
```

</TabPanel>

</Tabs>

## Next steps

- [MCP server](../MCP/index.md): the tools and permissions behind `mcpServers`.
- [LangChain](langchain.md): the same lineage capture for LangChain agents.
