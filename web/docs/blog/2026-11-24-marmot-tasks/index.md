---
draft: true
slug: marmot-tasks
title: "Introducing Marmot Tasks"
authors:
  - name: Bruno Schaatsbergen
    url: https://github.com/bschaatsbergen
image: /img/tasks-run-result-light.png
description: "Marmot Tasks puts AI agents to work on your knowledgehouse. Ask a question in plain words and an agent answers it in the background, when you ask, on a schedule or when something changes, with every number traced to the query it came from."
tags: [announcement, tasks, ai, marmot-cloud]
keywords:
  - marmot tasks
  - ai data agent
  - scheduled data questions
  - governed ai queries
  - knowledgehouse
---

import { CalloutCard } from '@site/src/components/DocCard';
import { ThemedImg } from '@site/src/components/ThemedImg';

Marmot knows your data. Now it puts that knowledge to work with AI.

With Marmot Tasks, you ask a question about your data in plain English, and AI answers it for you. It can answer when you ask, every week, or whenever something changes in your catalog, your pipelines or your alerts. It runs in the background, queries with your access, and shows you exactly where every number came from. No notebook, no cron job, no "can someone pull the numbers for this".

<!-- truncate -->

<ThemedImg
  lightSrc="/img/tasks-run-result-light.png"
  darkSrc="/img/tasks-run-result-dark.png"
  alt="A completed run of the Weekly returns check task: Kenya Peaberry is returned at 40.0% of units ordered against 6.0% for the rest of the range, with a table of units ordered and returned per coffee"
  size="panel"
/>

That's a real run. We asked which coffee gets sent back the most in our demo coffee shop. Fifteen seconds later Marmot had found the catalog's tables, written the SQL, run it, and come back with an answer: Kenya Peaberry, returned at 40% against 6% for everything else, and it's one product, not a roast or an origin problem.

## From catalog to knowledgehouse

A catalog tells you where things are. A knowledgehouse tells you what they say. Marmot already has the map: every table, every column, every owner, every line of lineage, and the knowledge your team has written down. Tasks puts an agent on top of it that can read that map, ask the data itself, and hand you the answer.

You can already do a lot of this from your own desk. Connect Claude, Cursor or any [MCP client](/blog/connect-marmot-to-claude-desktop) to Marmot and ask away. Tasks is the other half:

- It runs on the server, not on your laptop. Close the lid and the Monday report still lands.
- It's shared. Your whole team sees the same tasks and the same results, in Marmot, next to the data they're about.
- It runs when it matters. When you ask, once, on a schedule, or when something happens: a schema changes, a pipeline fails, an alert fires.

## Write it like you'd ask a colleague

Creating a task takes four short steps: when it runs, what to do, what it may do, and a last check.

<ThemedImg
  lightSrc="/img/tasks-new-light.png"
  darkSrc="/img/tasks-new-dark.png"
  alt="The Check step of a new task: it runs every Monday at 09:00 UTC, asks which coffee gets returned the most, only reads, and is named Weekly returns check"
  size="panel"
/>

Don't know where to start? Marmot looks at what your instance has and offers ready-made tasks, such as a weekday freshness check on your most-used tables or an explanation whenever a schema changes. Pick one and you're at the last step.

## Every number has a receipt

Agents are great at sounding sure. So the agent in Tasks never gets to type a number. It writes its answer with placeholders, points each one at a cell of a query it ran, and Marmot fills in the value from the stored result itself. A number with no query behind it is sent back, and if the agent keeps doing it, the run fails rather than guess.

Click any figure and you land on the query that produced it:

<ThemedImg
  lightSrc="/img/tasks-run-trace-light.png"
  darkSrc="/img/tasks-run-trace-dark.png"
  alt="The run's step list with query q3 expanded, showing the SQL that computed the return rate for Kenya Peaberry and for the rest of the range, and a link to open it in query audit"
  size="panel"
/>

The full step list is there too: what the agent was thinking, every catalog search, every table it looked at, every query and its SQL.

## Safe enough to leave running

- No access of its own. A task runs as the person who last saved it, with their grants, checked again on every call. Revoke a grant mid-run and the next query is refused.
- Audited like a person. Every query lands in [query audit](/docs/query-audit).
- Bounded. Each run has limits on steps, queries, rows, tokens and time, and a schedule can't fire more than once every five minutes.
- Reads by default. Out of the box a task searches the catalog, reads schemas and knowledge, and runs read-only queries. Nothing else.

## When reading isn't enough

Some questions need more than your data. Why is this pipeline failing? Which pod is crash-looping? For those, a task can use tools from a runner: a small process you run next to a system, such as a Kubernetes cluster or a GitHub repository, that holds its credentials and decides what it allows.

Reads, such as a pod's logs, let the task see what's wrong. Changes, such as restarting a workload or opening a pull request, are only ever proposed. Nothing happens until people approve, and a change that could destroy data always needs two of them. Hook up Alertmanager, Grafana or Datadog, and an alert can start the task that explains it, with any change it proposes held to the thing that alert was about.

## Psst: it's about to remember

Here's the part we weren't supposed to tell you yet.

Next up, Marmot gets a memory. Every task it runs teaches it something about your data: how your team defines revenue, which table is the source of truth, what a status code really means. That knowledge won't stay inside one run or one person's head. It gets shared across your teams and colleagues, so finance's hard-won definition of an active customer is there when marketing asks the same question.

Your colleagues teach it once, and everyone benefits. The more your organization asks, the more Marmot knows, and the better every answer gets for the next person. A self-learning knowledgehouse that gets smarter every time someone uses it.

We're very excited. Our coffee budget is very nervous.

## Try it

Tasks is live on Marmot Cloud, on every plan, including Free. Open Tasks in the sidebar, hit New task, and ask it the question you've been meaning to ask your data all week. Then tell us what it found. The [Tasks docs](/docs/next/Cloud/Tasks) have the full walkthrough.

<CalloutCard
  title="Join the Community"
  description="Show us your best task, tell us what broke, and get a front-row seat for the memory layer on Discord."
  href="https://discord.gg/TWCk7hVFN4"
  buttonText="Join Discord"
  variant="secondary"
  icon="mdi:account-group"
/>
