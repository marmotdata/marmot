---
title: Run agents on your server
description: Choose the model agents run on, keep spend down, connect alerting systems and pause everything.
---

import { TipBox } from '@site/src/components/Steps';
import { ThemedImg } from '@site/src/components/ThemedImg';

# Run agents on your server

Agents run inside the Marmot server, which connects out to the language model they use. They reach your data and systems through the pipelines you already have. Anyone with the `user` role can [create one](../create-an-agent.md).

## Before you start

- [A language model is connected](models.md), with a context window of at least 32,768 tokens. An agent with many tools needs more.
- For webhooks and Grafana alerts, the server has an [encryption key](index.md#server).
- For alerts and webhooks, [`server.root_url`](index.md#server) is an address the sender can reach.
- For tools, the server can [run plugin tools](plugin-tools.md).

## Choose the model

Agents use the default model for agents, and drafts are written by the default model for chat. [Choose the defaults](models.md#choose-the-defaults) covers both. An agent can also name a model of its own.

Each agent sends what it reads to its model, which can include rows from your data. If that data must stay on your network, connect only models that run there.

A small model drafts and judges less well. Before you invite others, create a few agents whose answers you can check yourself.

## Choose who can use agents

| Permission | What it allows | Built-in roles |
| --- | --- | --- |
| `tasks:view` | See agents and their runs, without what they found | `user`, `admin` |
| `tasks:manage` | Create agents, and change your own | `user`, `admin` |
| `tasks:read` | Read what every agent found | `admin` |

To stop people creating agents, give them a [role](access-control.md) without `tasks:manage`.

## Limits and spend

Tokens are what a hosted model charges for. Each run stops at its token limit, which counts what is sent to the model and what comes back. These settings in `config.yaml` lower the most one run can use and let one agent run at a time:

```yaml
agents:
  max_concurrent_runs: 1
  defaults:
    max_tokens: 100000
  ceilings:
    max_tokens: 200000
```

A new agent starts with the defaults, and nobody can raise its limits above the ceilings. A lower ceiling also applies to agents you already have. The [configuration reference](index.md#agents) lists every setting.

How often agents run matters as much as how large each run is: one that runs every 5 minutes makes 288 runs a day.

### Set a monthly limit

An agent can have a [monthly limit in US dollars](../create-an-agent.md#set-a-monthly-limit) of its own. To limit all agents together, choose the number of tokens and restart Marmot:

```yaml
agents:
  tokens_per_month: 20000000
```

When the month's tokens are used up:

- agents stay on, but their runs stop and say why, and the owner of each agent is told once;
- nothing about the agent needs fixing, so Marmot doesn't list it as needing attention;
- agents can run again on the first day of the next month, in UTC, or once you raise the limit. Runs missed until then aren't made up.

Agents can pass the limit by a little. Marmot checks it between calls to the model, so the last call of a run can go over. When several runs are under way at once, each may use what was left when it started, up to its own token limit. For a tighter limit, set `max_concurrent_runs` to `1`.

The limit counts only runs of agents, and deleting an agent doesn't give its tokens back. Conversations with Ask Marmot and drafting an agent don't count. As a second safeguard, set a spending limit with your model provider too.

### What a run cost

When a run ends, Marmot estimates its cost in US dollars from its tokens and the [model's prices](models.md#how-marmot-estimates-cost). The API returns it with the run's tokens as `estimated_cost_usd`. A price you change later applies only to new runs, and a run has no estimate when Marmot doesn't know the model's price.

It is an estimate, and your provider's bill is what counts. See [how Marmot estimates cost](models.md#how-marmot-estimates-cost).

## Add an alert source

An alert source is an address that an alerting system or your own script sends to, with a secret that proves who sent it. One source can start any number of agents. Only administrators can add one.

1. Open **Settings → Alert sources** and select **Add alert source**.
2. Choose the system: Alertmanager, Grafana, Datadog, or a webhook for anything else. Then enter a name, such as `production`.
3. Copy the address and the secret. Marmot shows the secret only once:

   <ThemedImg
     lightSrc="/img/alert-source-secret-light.png"
     darkSrc="/img/alert-source-secret-dark.png"
     alt="Set up production, with the address and the secret of a new Alertmanager source, a Copy button for each and how to send the secret"
     size="dialog"
   />

4. Set up the sender:

| System | Where the secret goes |
| --- | --- |
| Alertmanager | The credentials of the webhook receiver's `authorization` |
| Grafana | The HMAC secret of a webhook contact point |
| Datadog | A custom header of the webhook, `X-Marmot-Webhook-Secret` |
| Webhook | The key you [sign each request](../agent-triggers.md#webhooks) with |

In Alertmanager, that looks like this:

```yaml
receivers:
  - name: marmot
    webhook_configs:
      - url: <address>
        http_config:
          authorization:
            credentials_file: /etc/alertmanager/marmot-secret
```

<TipBox variant="warning" title="Treat the address and secret as a password">
Anyone who has both can start the agents that listen to this source and choose the text they read. Every change such a run asks for needs approval.
</TipBox>

If the secret leaks, open the source's menu and select **Replace secret**. That also changes the address, and the old ones stop working at once. A server can have up to 50 alert sources.

## Pause everything

To stop every change, open **Settings → Plugins**, open the **Tools** tab and select **Pause all changes**. For agents this means:

- no agent can use a tool, not even one that only reads;
- an agent that has tools doesn't start on events, and the events that arrive meanwhile aren't run later;
- other agents, and those on a schedule, still run and report without tools.

To stop agents altogether, turn them off and restart Marmot. They are kept and start working again once you turn them back on:

```yaml
agents:
  enabled: false
```

## Check that it worked

Create an agent that starts on the alert source and fire a test alert. A run appears on the agent's page within seconds.

## Troubleshooting

| What you see | What to do |
| --- | --- |
| `no encryption key is configured` | Set [`server.encryption_key`](index.md#server) and restart Marmot. |
| The sender gets `401` | Check the address and the secret. After **Replace secret**, both have changed. |
| The sender gets `202` and no run starts | Check that the agent is on, listens to this source and isn't narrowed to another severity or label. The same alert starts it again only after 30 minutes. |
| `Agents here have used all the tokens they may use this month` | Wait until the date it gives, or raise [`agents.tokens_per_month`](#set-a-monthly-limit) and restart Marmot. |
| `No default model is chosen for agents` | Choose one under **Settings → Models**. The agent runs again by itself at its next time. |
| `whose runner is not running yet` | Nothing at first: the run waits and is tried again for 15 minutes. If it still fails, check that the pipeline's tools are running. |
| A run says the model's context window is too small | Raise the context window the model runs with, or give the agent fewer tools. |

## Next steps

- [Create an agent](../create-an-agent.md): try one with your model.
- [What an agent may do](../agent-access.md): access, approvals and who sees results.
- [Run plugin tools on your server](plugin-tools.md): limit what tools may do.
