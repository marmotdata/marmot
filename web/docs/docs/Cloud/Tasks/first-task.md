---
title: Run your first scheduled task
description: Create a task that reports the pipelines that failed this week, run it once, read what it found, schedule it for every Monday and post its results to a team's Slack channel.
---

import { Steps, Step, TipBox } from '@site/src/components/Steps';
import { ThemedImg } from '@site/src/components/ThemedImg';

# Run your first scheduled task

Build a task that answers "Which pipelines failed in the last 7 days, and why?" every Monday morning, and posts the answer to your team's Slack channel. You'll run it once first and read the result, so you know what the Monday post will say. [Create a task](create-a-task.md) and [When a task runs](when-tasks-run.md) cover the options this page skips.

## Before you start

- Your role holds `task:manage`.
- Some pipelines have run in your instance in the last 7 days. The task reads their recent runs, so it needs some to report on.

<Steps>
<Step title="Describe the task">

1. Open **Tasks** in the sidebar and select **New task**.
2. Under **What should it take care of?**, enter the question:

   ```text
   Which pipelines failed in the last 7 days, and why? For each one, give the
   error from its latest failed run and when it last succeeded.
   ```

3. Select **Set up manually**.

The question typed into the new task:

<ThemedImg
  lightSrc="/img/cloud-first-task-describe-light.png"
  darkSrc="/img/cloud-first-task-describe-dark.png"
  alt="The New task page with the question about failed pipelines typed under What should it take care of, and the Set up manually and Draft task buttons"
  size="panel"
/>

</Step>
<Step title="Name it and check its steps">

Select the pencil beside **Name this task** and enter `Failed pipelines this week`. The steps under the question say what the task will do when it runs:

- **Starts** says **Only when someone runs it**, so it won't run until you start it. You'll schedule it once you've seen a result.
- **Looks at** includes **Recent pipeline runs**, which is where the answer comes from.
- **May change** says **Changes nothing**, so the task only reads.

The task, ready to save:

<ThemedImg
  lightSrc="/img/cloud-first-task-review-light.png"
  darkSrc="/img/cloud-first-task-review-dark.png"
  alt="The task named Failed pipelines this week: it starts only when someone runs it, looks at the catalog, knowledge, recent pipeline runs and queries, changes nothing and keeps every result on the task page"
  size="panel"
/>

</Step>
<Step title="Run it now">

Select **Save and try it now**. Marmot creates the task, starts a run and opens the run's page, which shows **Working** while the agent looks at your pipeline runs.

</Step>
<Step title="Read the result">

When the run finishes, its **Result** lists the pipelines that failed, with each one's error and its last successful run. **What it did** lists every step the agent took, including its look at recent pipeline runs, so you can see where each answer came from.

If the run ends **Partly done** or **Not completed**, the result says why. Sharpen the question with **Edit** on the task's page, then select **Run now** to try again. [Read a task's results](results.md#run-statuses) covers every status.

</Step>
<Step title="Schedule it for every Monday">

1. Select **Back to task**.
2. Open the ⋯ menu beside the task's name and select **Repeat on a schedule**. The editor opens with **On a schedule** and **Repeating** chosen under **Starts**.
3. Set **Repeats** to **Every week**, **On** to **Monday** and **At** to `09:00`.
4. Select **Save task**.

The schedule, with the next run shown under it:

<ThemedImg
  lightSrc="/img/cloud-first-task-schedule-light.png"
  darkSrc="/img/cloud-first-task-schedule-dark.png"
  alt="The Starts step set to On a schedule, Repeating, every week on Monday at 09:00 UTC, with the next run shown and Every Monday at 09:00 UTC in short"
  size="panel"
/>

Schedules are in UTC. The task runs with your access, and saving it makes it run as you.

</Step>
<Step title="Post results to your team's Slack channel">

This step needs a Slack workspace connected under **Settings → Connections**, Marmot's bot in the channel and `team:manage` or ownership of the team. See [Get Tasks in Discord or Slack](chat.md#before-you-start).

1. Open **Settings → Teams**, select your team, such as Data Platform, and open its **Integrations** tab.
2. Under **Chat channels**, select **Add channel**.
3. Choose the **Workspace** and the **Channel**, such as `#data-platform`.
4. Under **Post**, choose **Results**.
5. Select **Add channel**, then **Send test** on the channel to check that Marmot can post there.

Each Monday the channel gets a post when the run hands in its result, with a link to read it in Marmot. A channel posts the results of every task, not only this one.

<TipBox variant="warning" title="Results can carry data">
**Include the start of each result** posts part of what the task found in the channel. Everyone in the channel sees it, whether or not they could see it in Marmot.
</TipBox>

</Step>
</Steps>

## Next steps

- [When a task runs](when-tasks-run.md): start a task when a pipeline fails instead of on a schedule.
- [Read a task's results](results.md): follow a number to the query it came from.
- [Get Tasks in Discord or Slack](chat.md): post failed runs and approvals too, and get approvals as direct messages.
