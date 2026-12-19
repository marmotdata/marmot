---
sidebar_position: 4
title: Read a task's results
description: Find what your tasks came back with, follow every number to its query, and see each step the agent took.
---

import { ThemedImg } from '@site/src/components/ThemedImg';

# Read a task's results

Reading results needs `task:read`, which the `task.reader` role and above hold. With only `task:view` you see tasks and their runs, but not what they found. See [Access, roles and limits](access-and-limits.md#roles).

## All your tasks

The Tasks page lists each task with its latest answer and when it runs next. Choose **Your tasks** or **Everyone's tasks** to see only yours or all of them. Above the list, **Needs you** shows changes waiting for your approval and tasks whose last run needs a look.

## A task and its runs

A task's page leads with its **Latest result**. Every number in it links to the query it came from: select one to open that query in [Query audit](../../query-audit.md). Under **Rests on**, the result lists the knowledge entries the agent read and used. Below it, **Runs** is the history of every run.

Open a run to see how the agent got there. Under **What it did**, it lists each step in order: what it was thinking, each search and table it looked at, and each query with its SQL.

<ThemedImg
  lightSrc="/img/tasks-run-trace-light.png"
  darkSrc="/img/tasks-run-trace-dark.png"
  alt="Two run_query steps, the second expanded to show its SQL and a link to open it in query audit"
  size="panel"
/>

To stop a run that's under way, select **Cancel run**.

## Run statuses

Most runs end Done. A run that answers only part of the question ends Partly done, and one that can't answer it ends Not completed or Declined. Each says why in its result, so open the run, then edit the question to sharpen it.

A run that stops with an error ends Failed, with the reason beside it:

| Reason | What to do |
| --- | --- |
| Step, token or time limit reached | Narrow the question, or name the tables to use |
| Numbers that could not be traced to a query | Ask for the figures you want explicitly, so the agent queries them |
| The identity this task runs as is not available | Its owner has left. Save the task to make it run as you, then resume it |
| Plan limit reached | Your plan's runs or tokens are used up until they reset |

## Notifications

Marmot doesn't notify you in the app when a run finishes. It notifies you when a change is waiting for your approval, or when something needs you on a task that runs as you. To get results or failed runs in a team's channel, see [Get Tasks in Discord or Slack](chat.md).
