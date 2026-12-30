---
title: Approving changes
description: Approve or decline a change to your systems, read its card, approve one in advance, undo it, stop everything and see who approved what.
---

import { ThemedImg } from '@site/src/components/ThemedImg';

# Approving changes

When a person or an agent uses a [plugin's tools](plugin-tools.md) to change a system, the change waits under **Changes** until a person approves it. Only changes [approved in advance](#approve-in-advance) and [small changes your server lets through](Configure/plugin-tools.md#let-small-changes-run-without-approval) don't wait. A model, a connected app, an API key and a service account can't approve. If something is going wrong now, [stop everything](#stop-everything).

## Approve or decline a change

The people who may approve a change get a notification that opens it, and **Changes** in the menu shows how many wait for you. With a linked chat account, you also get a [direct message](Chat/approvals-in-chat.md). Marmot doesn't notify you of a change that you asked for in a chat and can approve alone.

1. Open **Changes**. What waits for you is at the top, and the first one is open.
2. Check the target, the values and what the change affects. [What the card tells you](#what-the-card-tells-you) explains each line.
3. Select **Approve** or **Decline**. After you decline, you can select **Add a reason**, which whoever asked can read. Declining from Slack, Discord or Telegram takes no reason. An agent [gets it on its next run](#when-an-agents-change-is-declined).

<ThemedImg
  lightSrc="/img/change-waiting-light.png"
  darkSrc="/img/change-waiting-dark.png"
  alt="A change that Tomas Ruiz asked for, waiting for an approver, with the reason the model gave, is_paused going from false to true, the target, the risk and who it waits for, and buttons to approve and decline it"
  size="panel"
/>

The change runs as soon as it has its approvals. You approve exactly what the card shows: if the plan or the target has changed since, nothing runs.

A change waits for a day, also when you write another message in Ask Marmot. Whoever asked can take it back with **Cancel request**. Asking for the same change again while it waits, in Ask Marmot or over MCP, gives a link to the one that waits instead of a second one. From a terminal, [`marmot changes decide`](cli.md#marmot-changes) shows a change and opens its page for you to decide.

### When an agent's change is declined

The agent's next run is told what was declined, by whom and why, and what expired. For a week after a decline, Marmot also refuses the same change from that agent without asking anyone, unless its values or its target are different by then. If only the target is different, a person is asked, even when the change was approved in advance. If the agent had [read something first](#when-an-agent-read-something-first), a person is also asked that week when it wants the same tool on the same target with other values, unless that's exactly what was approved in advance. Its other changes follow their usual rules. A chat works the same way when someone else declined.

To take a decline back, open the change under **Changes** and select **Plan again**. That takes whoever declined it, or someone who may approve it. It then waits for approval as if it were new. To have the agent never ask for something, change its task.

## What the card tells you

| Line | What it says |
| --- | --- |
| **Affects** | What depends directly on the target, as far as the catalog knows |
| **Owner** | Who owns the target in the catalog. Left out when nobody does |
| **Managed by** | What else defines the target, such as Argo CD, and may put it back to how it was |
| **Risk** | The worst the tool can do. A small change shows it under **Details** |
| **Undo** | Whether you can [undo it](#undo-a-change) afterwards |
| **Needs approval because** | Why Marmot asks about a change it could otherwise make |
| **Agent's reason** | The agent's own words, which can be wrong |
| **Check before you approve** | Warnings from the plugin |

**Details** has the pipeline, who asked, when the change expires and exactly what the tool is given.

### When Marmot doesn't know

**Affects: Marmot cannot tell** doesn't mean that nothing depends on the target. Marmot couldn't match the target to one asset in the catalog, or you may not see assets. Look at the target itself, or ask the pipeline's owner, before you approve.

The other answers go only as far as the catalog does:

- **Nothing that Marmot knows of**: something Marmot doesn't catalog, or hasn't linked to it, can still depend on it.
- **perhaps 2 linked to it**: two assets are linked to it, and the links don't say which depends on which.
- **No "Managed by" line**: the catalog names nothing that manages it. Something still might.

## Who can approve

The pipeline's owner and administrators can approve. When a team owns the pipeline, so can its members. Owners also need `tool:approve`, which the built-in `user` role holds. Whoever saves an agent can [name other approvers](agent-access.md#what-needs-approval) for its changes.

You can approve a change you asked for yourself when you're one of those people. Otherwise it waits for someone else.

## What each risk takes

Each tool has a risk, set by its plugin:

| Risk | Example | What it takes by default |
| --- | --- | --- |
| **Only looks** | Read a task's log | Nothing. It runs straight away and is logged |
| **Small change** | Pause a DAG | 1 approval |
| **Can cost money or interrupt work** | Scale a workload | 1 approval |
| **Can destroy data** | Terminate a workflow | 2 approvals |

- **A recent sign-in**: a change needs a sign-in from the last hour when it can destroy data, can't be undone or recovers by itself, such as a restart. Marmot asks you to confirm it's you.
- **2 approvals**: the second must come within 15 minutes of the first, or both are needed again. If you asked for the change and may approve it, you count as one of the 2.
- **Only one administrator**: when nobody else may approve a change that can destroy data, an administrator can do it alone by typing the name of what it changes. Someone who is away still counts, so the change waits for them and expires after a day. A runner of your own has to [allow this](Configure/serving-reference.md#policy-file).

Whoever runs Marmot can ask for more approvals, or let small changes that agents and AI clients ask for [run without one](Configure/plugin-tools.md#let-small-changes-run-without-approval).

## Approve in advance

To stop being asked about the same change, tick **Don't ask again** before you select **Approve**. For 30 days, Marmot then uses that tool on that target by itself, whoever asks, agents included. The line under the box names the tool and the target, and says what may differ next time, such as "any replicas except 0". It then covers every other number too, unless the agent [read something first](#when-an-agent-read-something-first). A description or another text in the catalog doesn't count as that.

Nobody is told each time. These changes are listed under **Changes** and say **Approved in advance**, with your name.

### Changes that always ask

The box is missing, and an approval in advance doesn't count, when the change:

- can destroy data or can't be undone;
- needs 2 approvals;
- acts on a target that something else manages, according to the catalog. A restart, which recovers by itself, can still be approved in advance;
- names a target that fits more than one asset in the catalog;
- sets a number to 0, such as replicas;
- is an undo;
- comes from an agent that an alert or a webhook started;
- comes from an agent that was told text from outside Marmot, such as the message in an event that started it, or why a pipeline failed when an event started it. This also applies when the agent's previous result was based on such text;
- goes through a runner whose policy file doesn't [allow it](Configure/plugin-tools.md#limit-what-tools-may-do).

### When an agent read something first

What an agent reads can lead it to a change you didn't expect. So when it used another tool in that run or read data that looks sensitive, an approval in advance counts only when both are true:

- **It is the exact change you approved**, with the same values. If a value was left out, such as the version to roll back to, it must also lead to the same result.
- **The approval wasn't used in the last 25 minutes.** A change that is needed again so soon probably didn't help. After that it counts again by itself. While the card waits, later runs of that agent that ask for the same change are given that card, until somebody decides or it expires after a day.

If you tick **Don't ask again** on the card of such a change, the line under the box says "only this exact change". It takes the place of your last approval for the same tool and target.

What an agent reads can still decide when it makes the change, so approve in advance only what may happen at any time.

In chat and in the terminal, a change that ran this way says what the agent read under **Read before it**, and that you had approved it under **Why nobody was asked**.

### Why Marmot asks again

An approval in advance stops counting when:

- the pipeline's settings or the tool changed, for example after a plugin update;
- 30 days have passed, or someone selected **Ask each time**;
- you lost the right to approve the change;
- an agent [read something first](#when-an-agent-read-something-first), and the change isn't the exact one or the approval was used in the last 25 minutes. The approval stays in place for later changes;
- the change is now one that [always asks](#changes-that-always-ask).

To renew an approval that no longer counts, tick **Don't ask again** on the change that waits.

### End it, or forbid a change

To be asked again, find the entry under **Approved in advance** on **Changes** and select **Ask each time**. You can end your own, and those for pipelines whose changes you may approve. Declining a change doesn't end the approval you gave before, but the agent that asked [can't make that change for a week](#when-an-agents-change-is-declined).

To forbid a change whoever approves it, whoever runs Marmot adds the tool to [`deny` in the policy file](Configure/plugin-tools.md#limit-what-tools-may-do).

## Break-glass changes

When something else manages a target, such as Argo CD, make the change there. A plugin can refuse to make it directly, and then says where it belongs.

A break-glass tool makes the change directly anyway. Use it only when the usual way is broken and the change can't wait. An administrator has to switch it on beforehand, on the pipeline's **Tools** tab, where it says **Goes round what manages it**.

1. Ask for the change as usual. Its card warns that the change may be put back.
2. The first person to approve says why it's needed now. The next one reads that reason on the card. It takes the same approvals as a change that can destroy data.
3. Afterwards, find it under **To follow up** on **Changes**. Make the same change where the target is defined, then select **Close**.

Most plugins have no break-glass tool. Kubernetes has [three](Populating/kubernetes-tools.md#in-an-emergency). An administrator can also [let the ordinary tools change managed workloads](Populating/kubernetes-tools.md#change-a-managed-workload). Marmot keeps no follow-up for those, so turn the setting off again and make the change where the target is defined.

## Undo a change

Open the change under **Changes** and select **Undo**. This asks for the opposite change, which needs at least as many approvals as the first. You need `tool:approve` to ask for it.

The card says before you approve whether a change can be undone:

| **Undo** says | What it means |
| --- | --- |
| **Can be undone afterwards** | Marmot can ask for the opposite change |
| **Only once … is switched on for this pipeline** | Switch on the opposite tool on the pipeline's **Tools** tab first |
| **Not needed, since it recovers by itself** | There is nothing to put back, such as after a restart |
| **Cannot be undone** | The plugin can't reverse it, such as a message that was deleted |

A change that could be undone can lose its undo when the pipeline's settings change, because the undo could reach another system. It also has no undo while another one waits, or once it was undone. The card then says why.

## Stop everything

Select **Stop everything** under **Changes**, or run [`marmot changes stop`](cli.md#marmot-changes). It acts at once, without asking first, and takes `tool:manage`, which administrators hold.

- Agents under way are cancelled within seconds, and none starts.
- No change can be approved, and no plugin tool runs, not even one that only reads.
- A change that was already sent may or may not have happened. Its card says so. Look at the target before you ask for it again.

To start again, select **Resume** under **Changes**. That takes the same permission and a person signed in to Marmot. Changes that still wait can then be approved. An agent whose scheduled time passed runs once, and events that arrived meanwhile are not run.

## See who approved what

Open **Changes** and filter by status or pipeline, then open a change. **History** lists who asked, who approved or declined it and when it ran:

<ThemedImg
  lightSrc="/img/change-history-light.png"
  darkSrc="/img/change-history-dark.png"
  alt="The history of a change that tomas.ruiz asked for and priya.nair approved, then sent to the plugin, done and undone, each with its time"
  size="dialog"
/>

You see the changes you asked for and those you may approve. Administrators see all of them, and can [export the record](Configure/plugin-tools.md#export-the-change-log) and [check that nobody altered it](Configure/plugin-tools.md#check-that-nothing-was-altered).

## What each state means

| State | What it means |
| --- | --- |
| **Waiting for you** | You can approve it. |
| **Waiting on others**, **Partly approved** | It needs someone else, or one more person. |
| **On hold** | Nobody can approve it now. The card says why, such as a tool that was switched off. |
| **Stopped** | Someone [stopped everything](#stop-everything). It still expires after a day. |
| **Running** | It was approved and sent. This takes up to 2 minutes. |
| **Done**, **Undone** | It ran, or it ran and was undone later. |
| **Failed**, **Refused** | It ran into an error, or it was turned down before anything ran. |
| **May have run** | Marmot sent it and didn't hear how it ended. Look at the target before you ask again. |
| **Out of date** | The target changed after the plan, so nothing ran. Select **Plan again**. |
| **Declined**, **Cancelled** | An approver said no, or whoever asked took it back. **Plan again** brings a declined change back. |
| **Expired** | Nobody approved it within a day. |

## Next steps

- [Change your systems from Ask Marmot](plugin-tools.md): switch on a tool and try it.
- [What an agent may do](agent-access.md): the rules for changes that agents ask for.
- [Run plugin tools on your server](Configure/plugin-tools.md): change how many approvals a tool needs.
