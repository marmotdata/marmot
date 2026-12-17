---
sidebar_position: 7
title: Let a task act
description: Give a task tools from a pipeline's plugin so it can look at another system, such as a cluster or a repository, and propose changes that people approve.
---

# Let a task act

On its own, a [task](index.md) only reads your catalog and data. To let it look at another system or propose a change to it, give it tools from a pipeline's plugin. A tool can read a pod's logs, restart a workload, open a pull request or post to a chat channel. Changes wait for the approvals you set, and [Approve changes](approve-changes.md) covers reviewing them.

## Before you start

- Your role holds `task:manage`.
- A pipeline offers the tools you want, in one of two ways:
  - **In Marmot**, for a system Marmot reaches through a connection, such as GitHub. On the pipeline's edit page, turn on **Run tools in Marmot** under **Tools**. This needs `ingestion:manage`, `task:manage` and `iam:manage`.
  - **In a [runner](../../Configure/serving-plugins.md)**, for a system on your own network, such as a Kubernetes cluster. The runner holds the system's credentials, and its own policy decides what it does. See [Let tasks act on a Kubernetes cluster](../../Populating/kubernetes-tools.md).

The pipeline's **Tools** section also sets how many people must approve each change. It can limit the values a tool takes, such as the repositories a task may change. A task can narrow these rules but never widen them.

## Give a task tools

1. Open the task's **Looks at** or **May change** step and select **Change**.
2. Search for the tool, such as **Read a pod's logs** or **Restart a workload**, and select it. Each tool says whether it changes things, whether it can be undone and whether it can destroy data.
3. For each change, choose how many different people must approve it.
4. Under **Approved by**, choose the people or teams who may approve it. Only they are told about the change and only they can approve it. Marmot starts with you.
5. Optional: open **Limits** to narrow what a tool may be used on, such as one namespace or one repository.
6. Select **Done**, then save the task.

Reads, such as a pod's logs, let the task see what's wrong and need no approval. A change the task proposes waits for its approvals before anything happens.

### Changes that need no approval

A small change that can be undone, such as **Post a report** to a Slack channel, can be set to **No approval** when the pipeline's rules allow it. Such a change still waits for its approvers when the run read anything that looks sensitive, such as a table tagged PII or a column named `email`. It also waits when the run read anything through another system's tools. That's why **Approved by if it uses sensitive data** stays on a change with no approvals.

### Tasks started by alerts

When an alert or a cluster problem starts a task, any change it proposes is held to the object that alert was about. To let it act more widely, turn on **May act beyond what the alert is about** under **Limits**.

## The rules every change follows

| Rule | Default |
| --- | --- |
| A change waits for approval for | 24 hours |
| All approvals must arrive within | 15 minutes of the first |
| Most changes one run may propose | 3 |

A change that can destroy data always needs two people, and never the person the task runs as. A change that can destroy data or can't be undone needs approvers who signed in within the last 5 minutes. If the same alert keeps coming back after a change, the task's actions pause and its owner is notified. **Settings → Tasks** shows the rules for your instance under **Rules for changes**.

## Pause a task's actions

To stop a task looking at or changing anything while you investigate, select **Pause actions** in the ⋯ menu on its page. It still runs and answers, and **Resume actions** turns them back on. **Changes it made** on the task's page lists everything it has changed and who approved it. Select **Check the record** there to confirm that no entry has been altered.

## Troubleshooting

| What you see | What to do |
| --- | --- |
| **Connect a source to let tasks read or change it.** | No pipeline offers tools yet. Turn on **Run tools in Marmot** on a pipeline, or set up a runner. |
| **This runner does not allow actions. Its policy has to turn them on first.** | Turn on tools in the runner's policy file. |
| **The runner's policy does not allow this action.** | Add the tool to the runner's policy, or choose another. |
| **The runner no longer offers this action. Remove it, or the task cannot be saved.** | Remove the tool from the task, or turn it back on in the runner's policy. |
| **Choose who approves this change.** | Pick at least one person or team under **Approved by**. |

## Next steps

- [Approve changes](approve-changes.md): review what a task proposes.
- [Get Tasks in Discord or Slack](chat.md): get approval requests in a channel or a direct message.
