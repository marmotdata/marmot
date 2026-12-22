---
title: Run agents on your server
description: Choose the model agents run on, keep spend down, connect alerting systems and pause everything.
---

import { TipBox } from '@site/src/components/Steps';

# Run agents on your server

Agents run inside the Marmot server, which connects out to the language model they use. They reach your data and systems through the pipelines you already have. Anyone with the `user` role can [create one](../create-an-agent.md).

## Before you start

- [A language model is connected](models.md), with a context window of at least 32,768 tokens. An agent with many tools needs more.
- For webhooks and Grafana alerts, the server has an [encryption key](index.md#server).
- For alerts and webhooks, [`server.root_url`](index.md#server) is an address the sender can reach.
- For tools, the server can [run plugin tools](plugin-tools.md).

## Choose the model

Agents use the **Default model for agents**, and drafts are written by the **Default model for chat**. [Choose the defaults](models.md#choose-the-defaults) covers both. An agent can also name a model of its own.

Each agent sends what it reads to its model, which can include rows from your data. If that data must stay on your network, connect only models that run there.

A small model drafts and judges less well. Before you invite others, create a few agents whose answers you can check yourself.

## Choose who can use agents

| Permission | What it allows | Built-in roles |
| --- | --- | --- |
| `tasks:view` | See agents and their runs, without what they found | `user`, `admin` |
| `tasks:manage` | Create agents, and change your own | `user`, `admin` |
| `tasks:read` | Read what every agent found | `admin` |

To stop people creating agents, give them a [role](access-control.md) without `tasks:manage`.

## Add an alert source

An alert source is an address that an alerting system or your own script sends to, with a secret that proves who sent it. One source can start any number of agents. Only administrators can add one.

1. Open **Settings → Alert sources** and select **Add alert source**.
2. Enter a name, such as `production`, and choose the system: Alertmanager, Grafana, Datadog, or a webhook for anything else.
3. Copy the address and the secret. Marmot shows the secret only once.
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

## Check that it worked

Create an agent that starts on the alert source and fire a test alert. A run appears on the agent's page within seconds.

## Troubleshooting

| What you see | What to do |
| --- | --- |
| `no encryption key is configured` | Set [`server.encryption_key`](index.md#server) and restart Marmot. |
| The sender gets `401` | Check the address and the secret. After **Replace secret**, both have changed. |
| The sender gets `202` and no run starts | Check that the agent is on, listens to this source and isn't narrowed to another severity or label. The same alert starts it again only after 30 minutes. |
| `No default model is chosen for agents` | Choose one under **Settings → Models**. The agent runs again by itself at its next time. |
| A run says the model's context window is too small | Raise the context window the model runs with, or give the agent fewer tools. |

## Next steps

- [Create an agent](../create-an-agent.md): try one with your model.
- [What an agent may do](../agent-access.md): access, approvals and who sees results.
- [Run plugin tools on your server](plugin-tools.md): limit what tools may do.
