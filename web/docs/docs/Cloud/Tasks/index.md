---
sidebar_position: 1
title: Tasks
description: Marmot Tasks puts an AI agent to work on your catalog, your data and the systems around them. A task runs on a schedule, when something happens or when you ask, looks into it with your access, reports what it found and proposes changes that people approve.
---

import { ThemedImg } from '@site/src/components/ThemedImg';
import { DocCard, DocCardGrid } from '@site/src/components/DocCard';

# Tasks

A task is a job you hand to an AI agent in plain words. It runs on a schedule, when something happens or when you ask, and works with your access. It can search the catalog, query your data, read pipeline runs, logs and pull requests, and propose changes in other systems. It reports back on the task's page, in Discord or Slack, or both. A task never changes anything without the approvals you set, and every number in its answer links to the query it came from.

Tasks is part of Marmot Cloud, on every plan. The Free plan comes with a limited number of runs. [Your first task](first-task.md) builds one from start to finish.

A task reads as four steps: what starts it, what it looks at, what it may change and how it tells you:

<ThemedImg
  lightSrc="/img/cloud-create-task-review-light.png"
  darkSrc="/img/cloud-create-task-review-dark.png"
  alt="A new task named Weekly GMV check: it starts every Monday at 09:00 UTC, looks at the catalog, knowledge, recent pipeline runs and queries, changes nothing and keeps every run's result on the task page"
  size="panel"
/>

## What a task can take on

A task can take on anything you would ask a colleague to check, explain or fix, as long as Marmot can reach the systems involved. For example:

- **Report failed pipelines**: every Monday, list the pipelines that failed in the last 7 days with each one's error, and post the list to your team's Slack channel.
- **Explain an alert**: when an alert fires, read the metrics and logs around it, say what most likely caused it and offer a rollback for people to approve.
- **Fix a failed release**: when a Flux release fails, find the cause and open a pull request with the fix.
- **Explain a schema change**: when an asset's schema changes, say which columns changed and what else in the catalog mentions them.
- **Find undocumented tables**: every Monday, list the tables that have no description, with each one's source.

Most of these come as ready-made tasks, along with others such as a weekday check on the freshness of your busiest tables or a weekly summary of open pull requests. Marmot offers only the ones your instance can run, based on its pipelines and tools.

## How a task starts

You describe the job under **What should it take care of?** and select **Draft task**. Marmot drafts every step from your words, asks you only what it can't work out and notes what it assumed. Nothing is saved until you create the task. You can also select **Set up manually**, or start from a ready-made task. [Create a task](create-a-task.md) covers each way.

Each task has one trigger:

- **Only when someone runs it**, from the task's page.
- **On a schedule**, once or repeating, down to every 5 minutes.
- **When something happens**: an asset is added, removed or changed, or a pipeline run finishes. An alert from Alertmanager, Grafana or Datadog can start it too, and so can a cluster problem such as a workload that keeps crashing.

[When a task runs](when-tasks-run.md) covers schedules, events and what happens when the same problem is reported again.

## What a task can look at

Every task can search the catalog, read [knowledge](../../knowledge.md) entries such as definitions and runbooks, see recent pipeline runs and run read-only [data queries](../../data-queries.md). It does all of this as the person who last saved it, under their [query access](../query-access.md), and every query is recorded in [Query audit](../../query-audit.md).

To look further, add tools from a pipeline's plugin to the task. A task can read a pod's logs and a workload's status in Kubernetes, query metrics and logs in Grafana, and read files and pull requests in GitHub.

## What a task can change

The same plugins offer changes. A task can restart, scale or roll back a workload in Kubernetes and reconcile or suspend a Flux object. It can open, comment on or review a pull request in GitHub, and post to a Slack or Discord channel. A task proposes a change with the evidence behind it and a plan of what will change. [Let a task act](let-a-task-act.md) covers adding tools and choosing who approves each change.

## How changes stay safe

When you add a change to a task, you choose who approves it and how many people must. Then:

- The approvers see exactly what will change, why the task proposed it and the reads it rests on. Text the task read from a system, such as a log line, is marked as unchecked.
- A change that can destroy data always needs two people, and never the person the task runs as.
- A change that can destroy data or can't be undone needs approvers who signed in within the last few minutes.
- A small change that can be undone, such as posting a report to a channel, can run without approval. It still waits for approval if the run read anything that looks sensitive, such as a table tagged PII.
- A task started by an alert may only act on what that alert is about, unless you allow more.

A task's actions pause when the same alert keeps coming back after a change, and you can pause them yourself with **Pause actions**. Every change a task made is listed on its page under **Changes it made**, and a change that can be undone can be undone from there. [Approve changes](approve-changes.md) covers reviewing a change.

## Where results go

Every run's result is kept on the task's page, which leads with the latest one. The agent never types a number itself: each one points at a cell of a query it ran, so you can select any number to see where it came from. The result also lists the knowledge entries it rests on, and each run shows every step the agent took. [Read results](results.md) covers runs and their statuses.

The Tasks page shows what needs you first: changes waiting for your approval and tasks whose last run needs a look. A team can also get results, failed runs and approvals in a [Discord or Slack channel](chat.md), and you can get the approvals you can act on as direct messages.

## Limitations

- A task can only reach what the person it runs as can reach, and only the tools you add to it. It doesn't edit the catalog itself.
- Each run stops at a limit on steps, queries, rows, tokens and time, and your plan limits tasks, runs and tokens. See [Access, roles and limits](access-and-limits.md).
- Schedules are in UTC.

## Next steps

<DocCardGrid>
  <DocCard
    title="Your first task"
    description="Report the pipelines that failed this week, every Monday, in Slack"
    docId="Cloud/Tasks/first-task"
    icon="mdi:flag-checkered"
  />
  <DocCard
    title="Create a task"
    description="Draft a task from a sentence, set it up manually or start from a ready-made one"
    docId="Cloud/Tasks/create-a-task"
    icon="mdi:plus-box-outline"
  />
  <DocCard
    title="When a task runs"
    description="Run on demand, on a schedule or when something happens"
    docId="Cloud/Tasks/when-tasks-run"
    icon="mdi:calendar-clock"
  />
  <DocCard
    title="Read results"
    description="Follow every number to its query and see each step the agent took"
    docId="Cloud/Tasks/results"
    icon="mdi:file-document-check-outline"
  />
  <DocCard
    title="Access, roles and limits"
    description="Whose access a task uses, the roles for tasks and how far a run can go"
    docId="Cloud/Tasks/access-and-limits"
    icon="mdi:shield-account"
  />
  <DocCard
    title="Start tasks from alerts"
    description="Connect Alertmanager, Grafana or Datadog so an alert can start a task"
    docId="Cloud/Tasks/alert-sources"
    icon="mdi:bell-ring-outline"
  />
  <DocCard
    title="Let a task act"
    description="Give a task tools to look at and propose changes to other systems"
    docId="Cloud/Tasks/let-a-task-act"
    icon="mdi:tools"
  />
  <DocCard
    title="Approve changes"
    description="Review, approve, reject and undo the changes tasks propose"
    docId="Cloud/Tasks/approve-changes"
    icon="mdi:check-decagram-outline"
  />
  <DocCard
    title="Discord and Slack"
    description="Post approvals, failed runs and results to a team's channel"
    docId="Cloud/Tasks/chat"
    icon="mdi:forum-outline"
  />
</DocCardGrid>
