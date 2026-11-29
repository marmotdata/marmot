---
sidebar_position: 1
title: Tasks
description: Marmot Tasks puts an AI agent to work on your catalog and data. It answers a question on a schedule or when something changes, runs governed queries with your access, and links every number to the query it came from.
---

import { ThemedImg } from '@site/src/components/ThemedImg';

# Tasks

A task is a question Marmot answers for you in the background. You write it in plain words and choose when it runs: when you ask, on a schedule, or when something changes in your catalog, your pipelines or your alerts.

An AI agent does the work. It searches the catalog, reads schemas and runbooks, and runs read-only [data queries](../../data-queries.md) with your access, the same way you would. Then it hands back an answer.

<ThemedImg
  lightSrc="/img/tasks-run-result-light.png"
  darkSrc="/img/tasks-run-result-dark.png"
  alt="A completed run of the Weekly returns check task: Kenya Peaberry is returned at 40.0% of units ordered against 6.0% for the rest of the range, with a table of units ordered and returned per coffee"
  size="panel"
/>

Tasks is part of Marmot Cloud, on every plan. The Free plan comes with a limited number of runs.

## Every number has a receipt

The agent never types a number into its answer. It points each one at a cell of a query it ran, and Marmot fills in the value from the stored result. Select any number to open the query behind it.

<ThemedImg
  lightSrc="/img/tasks-run-trace-light.png"
  darkSrc="/img/tasks-run-trace-dark.png"
  alt="The run's step list with query q3 expanded, showing the SQL that computed the return rate, and a link to open it in query audit"
  size="panel"
/>

If the agent writes a number it can't back with a query, Marmot sends the answer back. If it keeps doing so, the run fails rather than guess.

## Safe to leave running

A task has no access of its own. It runs as the person who last saved it, every query is checked against their [query access](../query-access.md), and every query is recorded in [Query audit](../../query-audit.md).

By default a task only reads. To let it look at or change another system, such as a Kubernetes cluster or a GitHub repository, you connect a runner and choose which tools it may use. Even then, a task only proposes changes, and nothing happens until people approve them.

## Next steps

- [Create a task](create-a-task.md) to ask your first question.
- [When a task runs](when-tasks-run.md) to schedule it or start it on an event.
