---
sidebar_position: 2
title: Create a task
description: Describe a task in your own words and let Marmot draft it, set it up manually or start from a ready-made task, then check its steps and create it.
---

import { ThemedImg } from '@site/src/components/ThemedImg';

# Create a task

Describe what a [task](index.md) should take care of, check the steps Marmot sets up from your words, and create it. The example on this page answers a question every Monday morning: which listing categories drove last week's change in GMV. [Your first task](first-task.md) walks through a complete task once, including posting its result to Slack.

## Before you start

- Your role holds `task:manage`. See [Access, roles and limits](access-and-limits.md#roles).
- You can query at least one source. A task queries with your access, so it can use the tables you can.

## Describe the task

1. Open **Tasks** in the sidebar and select **New task**. Before your instance has any tasks, the Tasks page opens on this step itself.
2. Under **What should it take care of?**, write the job as you'd ask a colleague. Say what to find out, compare and show. If you like, say when it runs and where the result goes:

   ```text
   Every Monday at 9am, find which listing categories drove the change in
   GMV last week, compared with the week before. Show GMV per category for
   both weeks, and name the sellers behind the biggest drops.
   ```

3. Select **Draft task**.

Marmot drafts the whole task from your words: a name, what starts it, what it looks at, what it may change and how it tells you. Nothing is saved yet. Under the steps, the draft can list:

- **Questions** that only you can answer. Pick or type an answer, and Marmot drafts the task again.
- **Assumed**, the choices Marmot made for you, such as a time.
- **Check before creating**, anything Marmot left out, such as a tool you can't give a task.

Naming the tables to use saves the agent a few steps, but it isn't required. If your team uses a term in a particular way, say what it means, or write it down in [knowledge](../../knowledge.md), which the agent searches.

### Other ways to start

- **Set up manually** skips the draft. The task's steps open with your words as they are, and you choose each step yourself. Marmot also falls back to this when it can't draft a task.
- Under **Start from a ready-made task**, select one of the tasks Marmot offers for your instance, or **Browse all ready-made tasks** to search them. A ready-made task fills in every step, and opens on the step that still needs your choice, such as which alert source to listen to.

## Check its steps

The draft opens as one page: the task's name, its words under **What it does**, the whole task in one sentence and its steps in the order they happen. Select **Change** on a step to open it, and **Done** to close it.

1. Select the pencil beside the name to rename it, such as `Weekly GMV check`.
2. Check **Starts**. For the example, it says **Every Monday at 09:00 UTC**. To change it, select **Change**, choose **On a schedule** and **Repeating**, set **Repeats** to **Every week**, **On** to **Monday** and **At** to `09:00`, then select **Done**.
3. Check **Looks at**. Every task can search the catalog, read knowledge, see recent pipeline runs and run queries.
4. Check **May change**. Leave it at **Changes nothing**, so the task only reads. To give a task tools that look at or change another system, see [Let a task act](let-a-task-act.md).
5. Check **Tells you**. Every run's result is kept on the task's page.

Schedules are saved in UTC. When you give a time in your words, Marmot reads it in your time zone and shows **Saved as** with the time in UTC. [When a task runs](when-tasks-run.md) covers schedules and events.

The **Starts** step set to every Monday at 09:00:

<ThemedImg
  lightSrc="/img/cloud-create-task-when-light.png"
  darkSrc="/img/cloud-create-task-when-dark.png"
  alt="The Starts step with On a schedule and Repeating chosen, repeating every week on Monday at 09:00 UTC, with the next run shown"
  size="panel"
/>

To change what the task does, edit its words under **What it does** and select **Update**. Marmot drafts the steps again and marks the ones that changed. While the words and the steps differ, **Create task** reads **Review changes**, so a task is never saved with words its steps don't show. Under **Runbooks that may help**, add a runbook from knowledge to write a line into the task asking it to follow that runbook.

## Create it

Select **Create task**, or **Save and try it now** to create it and start a run straight away. **Save and try it now** is offered only for a task that changes nothing.

The finished task, ready to create:

<ThemedImg
  lightSrc="/img/cloud-create-task-review-light.png"
  darkSrc="/img/cloud-create-task-review-dark.png"
  alt="The task named Weekly GMV check: it starts every Monday at 09:00 UTC, looks at the catalog, knowledge, recent pipeline runs and queries, changes nothing and keeps every run's result on the task page, with Back, Save and try it now and Create task"
  size="panel"
/>

## Check that it worked

The task's page opens, and on the Tasks page the task's row shows **Next:** with the coming Monday. If you chose **Save and try it now**, the run's page opens instead and shows **Working** until the agent hands in its result. See [Read a task's results](results.md).

## Change it later

Select **Edit** on the task's page to change any part of it, the same way as when you created it. Saving makes the task run with your access, and the edit page says so before you save, such as **Saving makes this task run as you instead of Jane Doe.** The ⋯ menu beside the name has **Pause** and **Resume**, **Rename task** and **Delete task**.

## Troubleshooting

| What you see | What to do |
| --- | --- |
| **You don't have access to create or edit tasks** | Ask an admin for a role that holds `task:manage`. |
| **Describe what the task should do.** | Write what the task should take care of before selecting **Draft task**. |
| **Marmot could not draft this task. Set it up manually below.** | Choose each step yourself, or go back and select **Draft task** again. |
| Drafting is refused after several drafts in a row | Wait a minute, or select **Set up manually**. |
| **Some fields need your attention before this task can be saved.** | Open the step marked with an error and fix it. |
| **Plan limit reached** | Your plan's tasks, runs or tokens are used up. Delete a task you no longer need, or wait for the allowance to reset. |
| Few or no ready-made tasks | Marmot offers only tasks your instance can run. Ask an admin for [query access](../query-access.md) to some tables. |
| **Run now** is refused | The task runs as someone else, and only that person can run it. Save it first to make it run as you. |

For runs that fail or don't complete, see [Run statuses](results.md#run-statuses).

## Next steps

- [When a task runs](when-tasks-run.md): start a task when something happens instead of on a schedule.
- [Let a task act](let-a-task-act.md): give a task tools to look at and change other systems.
- [Read a task's results](results.md): follow a number to the query it came from.
