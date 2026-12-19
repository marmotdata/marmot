---
sidebar_position: 5
title: Access, roles and limits
description: Whose access a task uses, the roles for working with tasks, and how far a single run can go.
---

# Access, roles and limits

## Whose access a task uses

A task runs as the person who last saved it. It can search, read and query only what they can, under the same [query access](../query-access.md) rules, and Marmot checks their access again on every query. If a grant is revoked mid-run, the next query is refused.

Saving a task hands it to whoever saves it. Renaming, pausing and resuming don't. Only the person a task runs as can start it with **Run now**, so to run someone else's task, save it first.

If that person leaves or is deactivated, the task pauses. Save it to make it run as you, then resume it.

Every query a task runs is in [Query audit](../../query-audit.md), recorded with the task's name.

## Roles

Grant these across the whole catalog. Admins have all of them.

| Role | Adds the permission | Can |
| --- | --- | --- |
| `task.viewer` | `task:view` | See tasks and their runs |
| `task.reader` | `task:read` | Also read results and what the agent did |
| `task.editor` | `task:manage` | Also create, edit, run and delete tasks |
| `task.approver` | `task:approve` | See tasks, read results and approve the changes tasks propose |

Setting up an alert source also needs `iam:manage`, which the `iam.admin` role holds, because an alert can start any task. So does changing the tools a pipeline offers tasks, together with `ingestion:manage`.

## Limits on a run

Each run stops when it reaches one of these:

| Limit | Default |
| --- | --- |
| Steps | 25 |
| Queries | 20 |
| Rows per query | 200 |
| Tokens | 300,000 |
| Time | 10 minutes |



## Plan limits

Your plan sets how many tasks you can have, how many runs a day and how many tokens a month. When you're close to either allowance, the Tasks page shows how much is left. Runs are counted over the last 24 hours, and tokens per calendar month. When either runs out, new runs are refused until the allowance frees up.
