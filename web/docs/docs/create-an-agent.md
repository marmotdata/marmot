---
title: Create an agent
description: Describe a job in one sentence, check the draft, save the agent, run it and read what it found.
---

import { Steps, Step } from '@site/src/components/Steps';
import { ThemedImg } from '@site/src/components/ThemedImg';

# Create an agent

An agent does a job for you on its own, such as telling you each morning which pipelines failed and why. You describe the job in a sentence and Marmot drafts the agent. Nothing runs until you save it.

An agent can do only what you can, and a change to another system waits for a person to approve it. [What an agent may do](agent-access.md) has the rules. To connect an agent that runs outside Marmot, see [Marmot for agents](Agents/index.md).

## Before you start

- You can create agents (`tasks:manage`). The built-in `user` and `admin` roles hold it.
- Marmot has a [language model](Configure/models.md) for chat, which writes the draft, and one for agents, which does the work. If only one is connected, it does both.
- A pipeline has run in the last day, so the example has something to report.

## Draft it, save it and run it

<Steps>
<Step title="Say what it should do">

Open **Agents**, select **New agent** if you already have some, describe the job and select **Draft agent**:

```text
Every weekday at 9:00, tell me which pipelines failed in the last 24 hours and why
```

You can write the same sentence in [Ask Marmot](ask-marmot.md), which answers with the draft on a card. Say what to check, when to do it and what you want to know. Marmot reads the time in your browser's time zone.

</Step>
<Step title="Read the draft">

The draft shows when the agent runs, what it may use, what it may ask to change and what Marmot assumed. Read all of it before you save:

<ThemedImg
  lightSrc="/img/agent-draft-light.png"
  darkSrc="/img/agent-draft-dark.png"
  alt="The draft of an agent named Failed pipelines, with its instructions, a schedule of every weekday at 09:00 London time, what it may use, that it changes nothing, and the Save agent button"
  size="panel"
/>

A language model writes the draft, and a small model can get it wrong. Look for a wrong day, a tool the job doesn't need and instructions that miss part of what you asked. Marmot picks the tables and columns from the catalog and lists its choice among what it assumed, such as which date a week is counted by. The schedule keeps to your time zone, so 9:00 stays 9:00 when the clocks change. To go by another place's clock, name it, as in "every Monday at 9:00 Toronto time". If Marmot can't tell whose clock you mean, it asks.

Change what isn't right. In Ask Marmot, select **Edit** to change the draft before you save it. When it asks you something about the draft, answer in the chat to get a new one, or save the draft as it is.

</Step>
<Step title="Save it">

Select **Save agent**, or **Save** in Ask Marmot. It now belongs to you, runs with your access and waits for its time.

</Step>
<Step title="Run it once">

On the agent's page, select **Run now**, so you see an answer today and not tomorrow at 9:00. An agent that waits for an event [runs on the last one it had](agent-triggers.md#run-an-agent-yourself).

</Step>
<Step title="Read what it found">

The result appears on the agent's page when the run ends. It names the pipelines that failed and gives the error Marmot recorded for each. For a job that runs in another system, such as an Airflow DAG, the agent needs a tool that reads that system's logs to say why it failed. For Airflow that is **Read a task's log**. See [Change your systems from Ask Marmot](plugin-tools.md) for switching a tool on.

Open the run and then **What it did** to see every step the agent took:

<ThemedImg
  lightSrc="/img/agent-run-light.png"
  darkSrc="/img/agent-run-dark.png"
  alt="A finished run whose result says that airflow-finance failed because its Airflow server refused the connection, with What it did open on the two steps it took"
  size="panel"
/>

When a number came from a query, select it to see which one. If a number can't be traced to something the run read or to your instructions, Marmot fails the run and doesn't show it. If the agent had already asked for a change, the run says which change is waiting instead.

</Step>
</Steps>

If the answer isn't what you wanted, edit the instructions and run it again. **Update** keeps when it runs, its tools and its limits unless your new words are about them, and lists what else would change. You also get a [notification](Notifications/index.md) each time a run ends. While one is unread, a newer result takes its place, so an agent that runs every few minutes leaves only the latest.

## Report to a chat channel

An agent can post what it finds to [Slack, Discord or Telegram](Chat/index.md). Add the channel for a team in **Settings → Chat** first. You can choose the channels of teams you are in, and an administrator can choose any.

1. Open the agent and select **Edit**.
2. Under **Reports to**, choose the channel.
3. Save the agent.

Everyone in the channel sees the results, also people who can't read them in Marmot. When the agent read data marked sensitive, the channel gets only a title and a link. When it finds nothing new, it posts nothing and the run is kept in Marmot.

An agent that starts on a webhook, an alert or a failed pipeline works on text from outside Marmot. The page then says **Posts what it receives to** your channel, and saving the agent allows that. Until you save it that way, the channel gets a title and a link. The first time, the agent's owner is told where to read the result. An agent on a schedule posts why your pipelines failed, but one that an event started and that then looks up other failures keeps its result in Marmot.

## Set a monthly limit

To cap what an agent spends on models, open **More settings** when you create or edit it and enter a **Monthly limit** in US dollars. Every model it uses needs a [price](Configure/models.md#how-marmot-estimates-cost).

The agent's page shows what it spent this month. Marmot checks the limit before each call to a model, so a run can stop part-way. Once the limit is spent, or too little is left for another call, the agent pauses and you get a notification. It goes on by itself on the first of the next month, in UTC, or as soon as you raise the limit. Runs it missed are not made up for, except that an agent with a single date and time that hasn't started yet runs then.

## Use more than one model

With several [models connected](Configure/models.md), **More settings** also offers:

- **If the model fails, use**: takes over the run when the agent's model returns an error, can't be reached, runs out of context or keeps writing tool calls that can't be read. A model that is only busy or slow doesn't count as failed.
- **Model that decides on changes**: takes over when the agent is about to change something. It appears once the agent may change something.

Neither gets [sensitive data that may not go to it](Configure/models.md#choose-where-sensitive-data-may-go).

## Check that it worked

In Ask Marmot, ask "What did my agents find today?". The agent's own page shows its latest result and when it runs next:

<ThemedImg
  lightSrc="/img/agent-page-light.png"
  darkSrc="/img/agent-page-dark.png"
  alt="The page of the agent Failed pipelines, with its next run today at 09:00, its latest result, what it does, whose access it uses, and the Edit and Run now buttons"
  size="panel"
/>

## Troubleshooting

| What you see | What to do |
| --- | --- |
| **Connect a language model to run agents** | An administrator [connects a model](Configure/models.md). You can save the agent in the meantime. |
| **Choose a default model for agents** | An administrator chooses the [default for agents](Configure/models.md#choose-the-defaults). |
| **Marmot could not draft this agent** | Fill in the page that opens yourself, or go back and try again. A larger model for chat drafts more reliably. |
| **The model did not answer in time**, or another reason about the model | An administrator checks the model in [Settings](Configure/models.md). |
| **Too many drafts in a short time** | Wait a minute, or select **Set up manually**. |
| **This looks like it contains a password or secret** | Remove it. Agents use the credentials of their pipelines. |
| **Step limit reached**, **Token limit reached** or **Time limit reached** | Ask for less in one run, or raise the agent's [limits](agent-access.md#limits-for-each-run). |
| **The result had numbers that could not be traced to a query** | Run it again. If it keeps happening, use a larger model for agents. |
| **This agent has nothing to run on yet** | It waits for an event that hasn't happened. The message says how to try it. See [run an agent yourself](agent-triggers.md#run-an-agent-yourself). |
| The agent is paused | Its page says why. See [why an agent is paused](agent-access.md#why-an-agent-is-paused). |

## Next steps

- [What starts an agent](agent-triggers.md): run it on an alert, a failed pipeline or a request from another system.
- [What an agent may do](agent-access.md): give it tools and choose who approves its changes.
- [Change your systems from Ask Marmot](plugin-tools.md): switch on the tools an agent can use.
- [Marmot in Slack, Discord and Telegram](Chat/index.md): ask about a result where it was posted.
