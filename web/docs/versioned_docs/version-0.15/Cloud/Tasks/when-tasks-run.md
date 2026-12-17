---
sidebar_position: 3
title: When a task runs
description: Run a task manually, on a schedule or when the catalog, a pipeline, an alert or a runner reports something.
---

# When a task runs

Every task has one trigger, which you choose in its **Starts** step: **Only when someone runs it**, **On a schedule** or **When something happens**. Whatever the trigger, you can also start a task manually with **Run now** on its page.

## Manually

For a question you only ask now and then, choose **Only when someone runs it**, then select **Run now** on the task's page whenever you want an answer.

## On a schedule

A task can run once at a date and time, or repeat every hour, day, weekday, week or month. The form shows its next run.

For anything else, open **More options** and enter a **Cron expression**, such as `30 6 * * 1,4` for 06:30 on Mondays and Thursdays.

Schedules are always in UTC, and a task can't run more often than every 5 minutes. If several runs were missed, it catches up with one run, not one for each.

## When something happens

A task can also start when something happens. Choose **Where from**, then **What happens**, then narrow it down under **Only when** if you like, for example to one provider, one pipeline or one alert severity.

The catalog can start a task when an asset is added or removed, or when its schema, lineage, description, owners or tags change. Marmot watches what it knows about your assets, not the rows inside them.

A pipeline can start a task when an ingestion run finishes. Choose whether that's when it succeeds, when it fails or either.

An alert can start a task when it starts firing or when it resolves. Connect your alerting system first: see [Start tasks from your alerts](alert-sources.md).

A runner can report problems in the system it serves, such as a Kubernetes workload that keeps crashing. See [Let tasks act on a Kubernetes cluster](../../Populating/kubernetes-tools.md).

### Repeats

The same problem is often reported more than once. Under **If the same problem is reported again**, you can start the task every time, or only again after a wait of 5 minutes to a day. Alerts and runner events wait 30 minutes by default.

### Events during a run

Under **If it's already running**, you also choose what happens to events that arrive while the task is running. By default the task waits, then runs once more for everything that arrived. It can also run once for each event in turn, or ignore events until it finishes.

If more than 50 events arrive in a minute, Marmot holds them, and the task's page shows **Events are held** with **Run held events** and **Discard held events**.

## Next steps

- [Read a task's results](results.md) to see what each run found.
