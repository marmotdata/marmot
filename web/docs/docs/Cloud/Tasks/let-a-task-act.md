---
sidebar_position: 7
title: Let a task act
description: Give a task tools from a runner so it can look at another system, such as a cluster or a repository, and propose changes that people approve.
---

# Let a task act

On its own, a task only reads your catalog and data. To let it look at another system, or propose a change to it, give it tools from a [runner](../../Configure/serving-plugins.md): a small process you run next to that system, which holds its credentials and decides what it will do.

A task never changes anything itself. It proposes a change, people approve it, and the runner makes it.

## Before you start

- You hold `task.editor`, or are an admin.
- A runner serves the system, with tools turned on in its policy. To set one up for a cluster, see [Let tasks act on a Kubernetes cluster](../../Populating/kubernetes-tools.md).

## Give a task tools

In the step that asks what the task may do, every tool the runner offers is listed with what it does and how many approvals it needs.

Reads, such as a pod's logs or a file in a repository, let the task see what's wrong. They need no approval. Changes, such as restarting a workload or opening a pull request, are only ever proposed.

Tick the reads and changes the task needs, then select Continue. You can require more approvals than the runner asks for, or narrow what a tool may be used on, but never widen what the runner allows.

When a task is started by an alert, any change it proposes is held to the object that alert was about.

## The rules every change follows

| Rule | Default |
| --- | --- |
| A change waits for approval for | 24 hours |
| Approvers must have signed in within | 5 minutes |
| All approvals must arrive within | 15 minutes of the first |
| Most changes one run may propose | 3 |

A change that could destroy data always needs two people, and never the person the task runs as. If the same alert keeps coming back after a change, the task's actions pause and its owner is notified.

## Pause a task's actions

To stop a task looking at or changing anything while you investigate, select Pause actions on its page. It still runs and answers. The same page lists everything the task has proposed, and who approved it.

## Next steps

- [Approve changes](approve-changes.md) to review what a task proposes.
