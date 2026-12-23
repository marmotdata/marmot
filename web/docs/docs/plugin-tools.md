---
title: Change your systems from Ask Marmot
description: Switch on a plugin's tools for a pipeline, ask for a change in Ask Marmot, approve it and undo it.
---

import { Steps, Step } from '@site/src/components/Steps';
import { ThemedImg } from '@site/src/components/ThemedImg';

# Change your systems from Ask Marmot

Let people ask Marmot to act on the systems you catalog, such as pausing an Airflow DAG or restarting a workload. Marmot shows what will change and waits for someone to approve it. [Approving changes](approve-changes.md) explains who can.

An agent can use the tools of every plugin. Ask Marmot can use them only where the installed version of the plugin takes changes from chat, and many plugins take them only from agents. This page pauses a DAG both ways.

## Before you start

- You have a pipeline whose plugin has tools. Its **Tools** tab lists them.
- You can manage tools and pipelines (`tool:manage` and `ingestion:manage`). The `admin` role holds both.
- Marmot has an [encryption key](Configure/index.md#server).
- [Ask Marmot](Configure/ask-marmot.md) has a model connected.

## Pause a DAG and undo it

<Steps>
<Step title="Say what the tools may touch">

Many plugins change nothing until you list what they may act on. Open the pipeline, select **Edit pipeline**, open **Tools** under **Configure** and add `orders_daily` under **DAGs**. Enter the pipeline's password or token again before you save, because Marmot reuses a saved one only while the plugin's settings stay the same.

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
  alt="A change card in Ask Marmot that would pause the DAG orders_daily, with is_paused going from false to true, its target and risk, and the Approve change and Cancel request buttons"
  size="dialog"
/>

</Step>
<Step title="Approve it">

Check the target, then select **Approve change** on the card. If you may not approve it, the change waits for the pipeline's owner or an administrator. They find it under **Changes**.

The change runs as soon as it has its approval, and the card says how it went.

</Step>
<Step title="Undo it">

Select **Undo** on the card, or open the change under **Changes** and select it there. This asks for the opposite change, which needs approval like any other. Approve it and the DAG runs again.

</Step>
</Steps>

## Ask through an agent

An agent can use every plugin's tools, whichever version is installed, and can make the change on a schedule too:

1. In Ask Marmot, write "Give me a button that pauses the orders_daily DAG in Airflow". You can also describe the job under **Agents**. See [Create an agent](create-an-agent.md).
2. In the draft, check that **Pause a DAG** is among the changes it may ask for, then select **Save agent**.
3. On the agent's page, select **Run now**.

The change waits under **Changes**, where you approve it and undo it.

## Check that it worked

Open **Changes**. The first change says **Undone**, and its **History** shows who asked, who approved and when it ran. In this one, one person asked and another approved:

<ThemedImg
  lightSrc="/img/change-history-light.png"
  darkSrc="/img/change-history-dark.png"
  alt="The history of a change that tomas.ruiz asked for and priya.nair approved, then sent to the plugin, done and undone, each with its time"
  size="dialog"
/>

## Troubleshooting

| What you see | What to do |
| --- | --- |
| Ask Marmot says that the plugin runs its tools only for agents | [Ask through an agent](#ask-through-an-agent). |
| Ask Marmot says it can't make the change | Check that the tool is switched on for the pipeline. |
| The switches are locked | The tab says why, such as a sign-in method that tools can't use. See [which pipelines can have tools](Configure/plugin-tools.md#which-pipelines-can-have-tools). |
| **The runner is not connected** | Open **Settings → Plugins** and the **Tools** tab. It says what the runner needs. |
| A message such as `tools.dags does not let tools change` | Add the DAG to the pipeline's **Tools** settings. |
| No **Undo** on a change that ran | The change says why. [What can't be undone](approve-changes.md#what-cant-be-undone) lists the reasons. |

## Next steps

- [Approving changes](approve-changes.md): who may approve and what each state means.
- [Run plugin tools on your server](Configure/plugin-tools.md): limit what tools may do and keep the audit log.
- [Ask Marmot](ask-marmot.md): what else you can ask.
