---
title: What starts an agent
description: Start an agent on a schedule, an event, an alert or a signed webhook, and what happens to events that repeat, arrive in a flood or can't be decided.
---

# What starts an agent

An agent starts when you run it, at a set time or when something happens. Each agent has one of these, and you can run any agent yourself as well. [Create an agent](create-an-agent.md) sets one up from a sentence.

| What starts it | Example | What it needs |
| --- | --- | --- |
| You | "Check it when I ask" | Nothing |
| A schedule | "Every Monday at 9:00", or once on a date | Nothing |
| A change in the catalog | An asset is added, removed or edited, or its schema or lineage changes | Nothing |
| A pipeline run | A run fails or succeeds | Nothing |
| A system you catalog | A workload in [Kubernetes](Configure/serving-reference.md#kubernetes-triggers) keeps crashing | The event switched on for the pipeline |
| An alert | An alert starts firing or resolves in Alertmanager, Grafana or Datadog | An [alert source](Configure/agents.md#add-an-alert-source) |
| A webhook | Your own script sends a request | An [alert source](Configure/agents.md#add-an-alert-source) |

You can narrow an event to what matters, such as one pipeline, asset type, namespace, severity or alert label. Catalog events say what changed about an asset. None of them says that rows in a table changed, so use a schedule and a query for that.

## Run an agent yourself

**Run now** on the agent's page starts it at once. An agent that waits for an event is given the last one that would have started it: the last request its webhook took, the last run of its pipeline that failed, or the last change or alert it was sent. The run's page says which, such as "Run manually with the request received today at 10:12".

| What starts the agent | If there has been no such event yet |
| --- | --- |
| A webhook | **Run now** is off. [Send a signed test request](#webhooks), and the agent runs on it |
| An alert | **Run now** is off. Send a test alert from your alerting system |
| A pipeline run or a change in the catalog | **Run now** is off until one happens |
| A system you catalog | It runs without one and looks at the system itself |

Marmot keeps the events it sent to agents for 14 days. A run has only events the agent was sent while it ran with the same person's access, and only what that person may see.

## Schedules and time zones

Schedules are kept in UTC and can run at most every 5 minutes. When you describe a time in words, Marmot reads it in your browser's time zone and saves it in UTC. When an agent ran and when it runs next are shown in your own time zone.

A schedule doesn't follow daylight saving time. An agent that runs at 9:00 in London in winter runs at 10:00 in summer, until you change its schedule.

If Marmot was stopped when an agent was due, the agent runs once when Marmot is back, however many times it missed. An agent never has two runs at the same time.

## Events

You can change the first three of these on each agent:

| What happens | What the agent does unless you change it |
| --- | --- |
| The same cluster problem or alert is reported again | Starts again only after 30 minutes |
| The same thing happens again in the catalog, a pipeline or a webhook | Starts every time |
| More events arrive while a run waits or is under way | Collects them and starts one run for all of them |
| More than 50 events arrive within a minute | Holds the rest until you run the agent on them or discard them |

A Kubernetes workload that stays unhealthy is reported once. It's reported again when it recovers and fails once more, or when Marmot restarts. An agent you turn on while a workload is already failing doesn't hear about it, so run that agent yourself.

A pipeline's first run can add thousands of assets. An agent that starts on added assets then gets one run about the first 50, and the rest wait for you.

When an event starts the agent, a tool that changes something may act only on what the event is about. You can lift that for each tool.

### What counts as a change in the catalog

It makes no difference whether a person, the API or a pipeline makes the change:

| Event | When it happens |
| --- | --- |
| Asset added | Marmot has an asset it didn't have. An asset that Marmot knows only from another asset's lineage counts once something describes it |
| Asset edited | Its description, owners, tags or other details change. New metadata that a pipeline finds, such as a row count, doesn't count |
| Schema changed | Its columns or fields change |
| Lineage changed | A link between two assets is added or removed. A filter on type or system matches either asset |
| Asset removed | The asset is deleted by a person or because its pipeline no longer finds it. The links that go with it aren't reported separately |

The asset that stands for an agent in the catalog never starts an agent.

A pipeline run counts as failed when it reports a failure, can't start or stops reporting and is cleaned up. A cancelled run starts nothing.

### Changes after an alert or a webhook

Whoever can raise an alert or send a request to a webhook chooses what the agent reads first. So every change such a run asks for needs approval, even one that otherwise runs without. It makes no difference whether the alert was sent to Marmot or Marmot fetched it.

### What the agent is told about an event

An event from a system you catalog, a pipeline or the catalog can carry text others wrote, such as a log line, a title or an error message. What the agent is told of it depends on what it may do:

| The agent | What it is told |
| --- | --- |
| May [change something without asking](agent-access.md#changes-that-run-without-asking) | What happened, to what, when, and a link if there is one. The text is left out, and the agent is told so |
| Asks before every change, or changes nothing | Everything, including the text |

So an agent that posts to #ops when a workload keeps crashing does so at once. If it needs the message, it can look it up with a tool that reads, such as one for logs.

If an event started the run and the agent then looks up why a pipeline failed, every change it asks for after that waits for approval. An agent on a schedule can still check your pipelines and post to a channel without asking.

A name longer than 128 characters, or with a space in it, counts as text.

The run's page shows everything the event said to those who may read its results.

### Events Marmot can't decide on

Before an event starts a run, Marmot checks a few things, such as whether everything is stopped. If it can't read them, for example because the database is overloaded, the event waits and Marmot tries again every 30 seconds.

After 15 minutes it stops trying, because the problem may be long over. The agent then gets one failed run for all such events, which says why, and its owner is notified. If the agent was paused in the meantime, there is no run.

## Alerts

Once an administrator has [added an alert source](Configure/agents.md#add-an-alert-source), any agent can start on its alerts.

Grafana can work without one. If a Grafana pipeline has the tool that lists alerts switched on, Marmot reads the firing alerts about once a minute. An alert source is faster.

Marmot reads them even when no agent uses them, so that it can say [which assets have something wrong](SDK/index.md#see-what-is-wrong-now), and stops within a minute of the tool being switched off. It reads a Kubernetes pipeline that has **List what is unhealthy** switched on in the same way. That starts no agents.

## Webhooks

Any system that can sign and send an HTTP request can start an agent. The administrator who [adds the webhook](Configure/agents.md#add-an-alert-source) gives you its address and secret.

Sign the time in Unix seconds, a full stop and the exact body with HMAC-SHA256. This script reads the address and the secret from the environment:

```bash
body='{"title": "Nightly load failed", "table": "orders_daily"}'
timestamp=$(date +%s)
signature=$(printf '%s.%s' "$timestamp" "$body" \
  | openssl dgst -sha256 -hmac "$MARMOT_WEBHOOK_SECRET" -hex \
  | sed 's/.* //')

curl "$MARMOT_WEBHOOK_URL" \
  -H "Content-Type: application/json" \
  -H "X-Marmot-Timestamp: $timestamp" \
  -H "X-Marmot-Signature: sha256=$signature" \
  -H "Idempotency-Key: nightly-load-2026-12-22" \
  -d "$body"
```

Marmot answers with how many events it took for agents that listen to this webhook:

```json
{"accepted":1}
```

- The signature works once and for 5 minutes, so sign each request again.
- `Idempotency-Key` is optional and names what the request is about. A request with the same key within 5 minutes counts as the same event, and the answer is `{"accepted":0}`. Without a key, Marmot compares the body.
- The body can be any UTF-8 text up to 256 KiB. The agent is given the first 4,000 characters, with credentials Marmot recognises removed.

The agent treats the body as data and never as instructions, and [every change it asks for needs approval](#changes-after-an-alert-or-a-webhook).

| Answer | What it means | What to do |
| --- | --- | --- |
| `202` | Marmot took the request | If `accepted` is `0`, no agent that is on listens to this webhook, or it was a repeat |
| `400` | The body isn't UTF-8 text, or the key is longer than 255 bytes | Correct the request |
| `401` | The address, secret, signature or time is wrong | Check that you sign the time and the body, and that the sender's clock is right |
| `409` | This signature was used before | Sign the request again with the current time |
| `413` | The body is over 256 KiB | Send less |
| `429` | Too many requests: after a burst of 20, about 1 a second is allowed | Wait for the seconds in `Retry-After` |
| `503` | Marmot couldn't record it, so nothing started | Wait for the seconds in `Retry-After`, then send it again |

## Limitations

- An event is lost if Marmot stops before it has recorded it, or if changes arrive faster than Marmot can record them. Use a schedule for a check that must not be missed.
- Marmot never starts a run again after a restart cut it short, because it may have asked for changes already. The run shows as failed.

## Next steps

- [What an agent may do](agent-access.md): whose access it uses and what needs approval.
- [Run agents on your server](Configure/agents.md): add alert sources and set limits.
- [Create an agent](create-an-agent.md): describe one and try it.
