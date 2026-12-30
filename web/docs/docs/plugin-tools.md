---
title: Change your systems from Ask Marmot
description: Switch on a plugin's tools for a pipeline, ask for a change in Ask Marmot, approve it and undo it.
---

import { Steps, Step } from '@site/src/components/Steps';
import { ThemedImg } from '@site/src/components/ThemedImg';

# Change your systems from Ask Marmot

Let people ask Marmot to act on the systems you catalog, such as pausing an Airflow DAG or restarting a workload. Marmot shows what will change and waits for someone to approve it. [Approving changes](approve-changes.md) explains who can.

An agent can use the tools of every plugin. Ask Marmot can use them too, except where the installed version of the plugin is an older one that takes changes only from agents. This page pauses a DAG both ways.

## Before you start

- You have a pipeline whose plugin has tools. Its **Tools** tab lists them.
- You can manage tools and pipelines (`tool:manage` and `ingestion:manage`). The `admin` role holds both.
- Marmot has an [encryption key](Configure/index.md#server).
- [Ask Marmot](Configure/ask-marmot.md) has a model connected.

## Pause a DAG and undo it

<Steps>
<Step title="Say what the tools may touch">

Many plugins change nothing until you list what they may act on. Open the pipeline, select **Edit pipeline**, open **Tools** under **Configure** and add `orders_daily` under **DAGs**. Enter the pipeline's password or token again before you save, because Marmot reuses a saved one only while the plugin's settings stay the same. Lists a read needs, such as **Jira projects tools may use** in Atlassian, are an exception: if you can manage tools, you can change them without the token. Once a tool that makes changes is on, a list such changes go by takes the token again.

The account the pipeline signs in with also needs permission to make the change. The plugin's own page says which.

</Step>
<Step title="Switch the tools on">

Open **Plugins**, select the pipeline and open its **Tools** tab. Under **What it can change**, switch on **Pause a DAG** and **Unpause a DAG**. The second is what undoes the first, so undo needs both:

<ThemedImg
  lightSrc="/img/plugin-tools-switched-on-light.png"
  darkSrc="/img/plugin-tools-switched-on-dark.png"
  alt="What an Airflow pipeline can change, with Pause a DAG and Unpause a DAG switched on, and Trigger a DAG run and Clear failed tasks of a run switched off"
  size="panel"
/>

Each tool shows **Starting** until it's ready, usually within half a minute.

</Step>
<Step title="Ask for the change">

Open Ask Marmot and ask in your own words:

```text
Pause the orders_daily DAG in Airflow
```

If Ask Marmot says that the plugin runs its tools only for agents, [ask through an agent](#ask-through-an-agent) instead.

Otherwise a card shows what will change. Nothing has happened yet:

<ThemedImg
  lightSrc="/img/plugin-tools-ask-light.png"
  darkSrc="/img/plugin-tools-ask-dark.png"
  alt="A change card in Ask Marmot that would pause the DAG orders_daily, with is_paused going from false to true, its target and risk, and buttons to approve and cancel it"
  size="dialog"
/>

</Step>
<Step title="Approve it">

Check the target, then select **Approve** on the card. If you may not approve it, the change waits under **Changes** for the pipeline's owner or an administrator.

The change runs as soon as it has its approval, and the card says how it went.

</Step>
<Step title="Undo it">

Select **Undo** on the card, or open the change under **Changes** and select it there. This asks for the opposite change, which needs approval like any other. Approve it and the DAG runs again.

</Step>
</Steps>

## Ask through an agent

An agent can use every plugin's tools, whichever version is installed, and can make the change on a schedule too:

1. In Ask Marmot, write "Give me a button that pauses the orders_daily DAG in Airflow". You can also describe the job under **Agents**. See [Create an agent](create-an-agent.md).
2. In the draft, check that **Pause a DAG** is among the changes it may ask for, then save it.
3. On the agent's page, select **Run now**.

The change waits under **Changes**, where you approve it and undo it.

## Check that it worked

Open **Changes**. The first change says **Undone**, and its **History** shows [who asked, who approved and when it ran](approve-changes.md#see-who-approved-what).

## Troubleshooting

| What you see | What to do |
| --- | --- |
| Ask Marmot says that the plugin runs its tools only for agents | Update the plugin, or [ask through an agent](#ask-through-an-agent). |
| Ask Marmot says it can't make the change | Check that the tool is switched on for the pipeline. |
| Ask Marmot stops when it reads a source | The model may not be sent what tools return. Someone who manages models can select **Allow…** where the answer stopped, then **Ask again**. For a model that is set not to be sent private data, they change that in **Settings → Models**. See [what that lets through](Configure/models.md#choose-where-sensitive-data-may-go). |
| The switches are locked | The tab says why, such as a sign-in through a connection. See [which pipelines can have tools](Configure/plugin-tools.md#which-pipelines-can-have-tools). |
| Only an event's switch is locked | The pipeline signs in with Marmot's identity, whose tokens are too short-lived to watch with. Use a stored credential for events. |
| `Marmot signed in as "pipeline:orders", which the system must trust` | Have the system trust that subject. It changes when the pipeline is renamed. See [workload identity](workload-identity.md). |
| **These tools are not running** | Open **Settings → Plugins** and the **Tools** tab. It says what the runner needs. |
| A message such as `tools.dags does not let tools change` | Add the DAG to the pipeline's **Tools** settings. |
| No **Undo** on a change that ran | The change says why. See [undo a change](approve-changes.md#undo-a-change). |

## Next steps

- [Approving changes](approve-changes.md): who may approve, what the card tells you and how to stop everything.
- [Run plugin tools on your server](Configure/plugin-tools.md): limit what tools may do and keep the audit log.
- [Ask Marmot](ask-marmot.md): what else you can ask.
