---
title: Approving changes
description: Who may approve a change to your systems, how risk decides what it takes, what each state means and which changes can't be undone.
---

import { ThemedImg } from '@site/src/components/ThemedImg';

# Approving changes

When someone uses a [plugin's tools](plugin-tools.md) to change a system, the change waits under **Changes** until a person approves it. By default every change needs approval, and only a person can give it, signed in to Marmot or in a direct message from a linked chat account. A model, a connected app, an API key and a service account can't.

## How it works

1. Someone asks for a change in Ask Marmot or through an [MCP client](MCP/index.md).
2. The plugin plans it: what it would change, the values before and after and any warnings.
3. The change waits under **Changes**. The people who may approve it get a notification, unless whoever asked can approve it alone. Once the change is decided, that notification says what became of it.
4. Someone selects **Approve**. If the target is still as it was when planned, the change runs.

The card says what happens, who is affected and whether it can be undone. Everything else is under **Details**:

<ThemedImg
  lightSrc="/img/change-waiting-light.png"
  darkSrc="/img/change-waiting-dark.png"
  alt="A change that Tomas Ruiz asked for, waiting for an approver, with the reason the model gave, is_paused going from false to true, the target, the risk and who it waits for, and the Approve and Decline buttons"
  size="panel"
/>

What you approve is that exact plan. If the plan changes while you read it, your approval doesn't count and Marmot shows you the new one.

## Who can approve

The pipeline's owner and administrators can approve. When a team owns the pipeline, so can its members. Owners also need `tool:approve`, which the built-in `user` role holds.

You can approve a change you asked for yourself when you're one of those people. Otherwise it waits for someone else.

Only the person who asked and the people who may approve can open a change. Whoever asked can cancel it while it waits, even without permission to approve.

You can also approve from a [direct message in Slack, Discord or Telegram](Chat/approvals-in-chat.md), once your chat account is linked. A change that needs 2 people or a recent sign-in is approved in Marmot.

## Approve in advance

To stop being asked about the same change, select **Don't ask again** before you approve. For 30 days, Marmot then makes that kind of change to that target by itself, whichever person or agent asks. The line under the box says what may differ next time, such as the number of replicas.

The box is missing when Marmot has to ask each time, such as when:

- the change can destroy data or can't be undone;
- something else manages the target, such as Argo CD;
- the change needs 2 approvals;
- the pipeline runs on [a server of your own](Configure/serving-reference.md) that doesn't take approvals in advance.

What was approved in advance is listed under **Changes**. Select **Ask each time** beside an entry to end it.

## Go round what manages a target

A plugin can offer a tool that changes a target directly although something else manages it, such as Argo CD. It's for when the usual way is broken and the change can't wait. The card warns that the change may be put back, and the first person to approve it has to say why it's needed now. The next approver reads that reason on the card.

Once the change ran, it stays on the Changes page under **To follow up**. Make the same change where the target is defined, so it isn't put back, then select **Close**.

## Risk

Each tool has a risk, set by its plugin:

| Risk | Example | What it takes by default |
| --- | --- | --- |
| **Only looks** | Read a task's log | Nothing. It runs straight away and is logged |
| **Small change** | Pause a DAG | 1 approval |
| **Can cost money or interrupt work** | Scale a workload | 1 approval |
| **Can destroy data** | Terminate a workflow | 2 approvals |

A change that can destroy data, or that isn't marked **Can be undone**, also needs a sign-in from the last hour. Marmot asks you to confirm it's you if yours is older.

If you ask for a change that can destroy data, you count as one of the 2 people when you may approve it.

When only one administrator could approve such a change, they can do it alone. Marmot then asks them to type the name of what it changes.

Whoever runs Marmot can ask for more approvals, or let small changes that can be undone [run without one](Configure/plugin-tools.md#let-small-changes-run-without-approval). That is off until they choose it in a file on the server, and a change asked for in a chat with Marmot always waits for someone, unless they [approved it in advance](#approve-in-advance).

## What each state means

| State | What it means |
| --- | --- |
| **Waiting for you** | You can approve it. |
| **Waiting on others**, **Partly approved** | It needs someone else, or one more person. The first approval lapses after 15 minutes by default. |
| **On hold** | Nobody can approve it now. The page says why, such as a tool that was switched off. |
| **Stopped** | Someone [stopped everything](#stop-everything). It keeps waiting. |
| **Running** | It was approved and sent. This takes up to 2 minutes. |
| **Done**, **Undone** | It ran, or it ran and was undone later. |
| **Failed**, **Refused** | It ran into an error, or it was turned down before anything ran. |
| **May have run** | Marmot sent it and didn't hear how it ended. Look at the target before you ask again. |
| **Out of date** | The target changed after the plan, so nothing ran. Select **Plan again**. |
| **Declined**, **Cancelled** | An approver said no, or whoever asked took it back. Whoever declined it can select **Add a reason**, which whoever asked can read. |
| **Expired** | Nobody approved it within a day. |

Writing another message in Ask Marmot doesn't close one of these changes. It keeps waiting under **Changes**.

## What can't be undone

**Undo** asks for the opposite change. It goes through approval again, and its tool must be switched on for the pipeline.

A change has no undo when:

- **the plugin can't reverse it**, such as a DAG run that has started or a message that was deleted;
- **it recovers on its own**, such as a rolling restart;
- **the pipeline's settings changed since**, because the undo could reach another system than the one that was changed;
- **an undo is already waiting or done**.

Before you approve, the card says under **Undo** whether that will be possible.

## Stop everything

An administrator can stop every agent and every change at once: select **Stop everything** under **Changes**, or run `marmot changes stop`. Agents under way are cancelled within seconds, none starts and nothing can be approved.

A change that was already sent may or may not have happened, and its card says so. Look at the target before you ask for it again.

To let everything go on, select **Resume** there. Changes that were waiting can then be approved.

## Limitations

- Read the target and the values before you approve. The reason on a change can be the model's own words, and a model can be wrong. When an agent looked nothing up before it asked, the reason says so.
- Marmot removes the pipeline's own credentials from what a plugin returns. It doesn't remove what someone typed into the request. [What redaction covers](Configure/plugin-tools.md#what-redaction-covers) has the details.

## Next steps

- [Change your systems from Ask Marmot](plugin-tools.md): switch on a tool and try it.
- [Run plugin tools on your server](Configure/plugin-tools.md): change how many approvals a tool needs.
- [Users, roles and access](Configure/access-control.md): choose who may ask for changes and approve them.
