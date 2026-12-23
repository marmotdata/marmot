---
title: Act on Docker containers
description: Read a container's logs, restart, stop and start containers with approval, and start an agent when a container is in trouble.
---

import { Steps, Step } from '@site/src/components/Steps';

# Act on Docker containers

Let [agents](../create-an-agent.md) find out why a container fails, restart it once someone approves, and start by themselves when something breaks. The filter from [Catalog a Docker host](docker.md) stays between Marmot and Docker and decides which calls are possible at all.

## Before you start

- A pipeline [catalogs your Docker host](docker.md).
- You can manage tools and pipelines (`tool:manage` and `ingestion:manage`).
- [Ask Marmot](../Configure/ask-marmot.md) and agents have a model connected. The model for agents [may receive sensitive data](../Configure/models.md#choose-where-sensitive-data-may-go), because Marmot counts what a tool returns as sensitive unless an administrator changes that.

## Read status, logs and resource use

Open the pipeline's **Tools** tab and switch on **Read a container's status**, **Read a container's logs** and **Read a container's resource use**. They need no change to the filter and no approval.

Logs are shown as the program wrote them, so a password that a program logs is shown too.

## Restart, stop and start

<Steps>
<Step title="Let the filter pass the changes">

In `docker-compose.override.yaml`, add the level to the filter's command and run `docker compose up -d`:

```yaml
    command: ["docker-proxy", "--listen", "docker-proxy:2375", "--level", "lifecycle"]
```

This adds restart, stop and start. No level creates containers, because whoever can create a container can create one that controls the machine.

</Step>
<Step title="Name the containers">

Select **Edit pipeline**, open **Tools** under **Configure** and add containers or compose projects by name under **Containers tools may change**. `*` stands for all of them. While the list is empty, nothing can be changed.

</Step>
<Step title="Switch the tools on">

On the **Tools** tab, switch on **Restart a container**, **Stop a container** and **Start a container**. Starting undoes stopping, so undo needs both. Restarting also starts a container that is stopped.

</Step>
<Step title="Ask for a change">

In Ask Marmot, write this and save the agent it drafts:

```text
Give me a button that restarts the jellyfin container
```

On the agent's page, select **Run now**. The change waits under **Changes**, where it names the containers that depend on this one, directly or through another. After you approve it, Marmot restarts the container and says whether it runs and is healthy.

</Step>
</Steps>

### Containers Marmot never changes

Marmot refuses to change a container it relies on, whatever the list says:

- the one it runs in, and any other that runs the Marmot image, such as the filter;
- the one whose network it uses, such as a VPN container, and all others that use it too;
- the one it reaches Docker through, if you use another proxy;
- those its Compose file says it depends on;
- a PostgreSQL on the same network, because it may be Marmot's database.

It can't tell when its database is somewhere else on the machine and reached through a published port. Protect that one, and any other container, with a label:

```yaml
    labels:
      marmot.tools: "false"
```

## Hear when a container is in trouble

On the **Tools** tab, switch on **Container in trouble** under **Events it watches for**. Then describe an agent that starts on it:

```text
When a container on my Docker host is in trouble, read its status and logs and tell me why
```

| What it reports | When |
| --- | --- |
| Stopped | The container ended by itself with an error and is still down |
| Crash loop | It restarted at least 3 times and still does |
| Unhealthy | Its own health check fails |

Each is reported once, after it has lasted 5 minutes, so a project that is starting up stays quiet. A container that someone stopped isn't reported, and neither is one that only fails because another it depends on is down. A container that was removed counts as down for an hour. Marmot doesn't report containers that were already down when it started to watch, or that went down while it couldn't reach Docker or shortly before or after that. A crash loop that outlasts a long restart of Docker can be reported again.

## Check that it worked

Open **Changes**. The change says **Done**, and its **History** shows who asked and who approved.

## Troubleshooting

| What you see | What to do |
| --- | --- |
| `the filter in front of Docker allows only reading` | Add `--level lifecycle` to the filter's command and run `docker compose up -d`. |
| `tools.containers does not let tools change` a container | Add it under **Containers tools may change**. |
| `is never changed by Marmot, because` | Marmot relies on this container. Change it on the Docker host. |
| **Not watching** beside **Container in trouble** | The line under it says why, such as a filter that has stopped. Marmot keeps trying and goes on from what it knew. |
| `The Docker filter serves 8 watchers at a time` | Eight pipelines already watch through this filter. Switch **Container in trouble** off on one of them. |
| `Marmot did not send this to` a model | [Say where the model runs](../Configure/models.md#choose-where-sensitive-data-may-go), or use one that may receive sensitive data. |
| `the container has changed since this was planned` | Ask again. Someone or something changed it in the meantime. |
| `Start that one first` | It uses the network or processes of a container that is down. Start the one it names. |
| `was started with --rm` | Stopping it would delete it. Stop it on the Docker host if you mean to. |

## Next steps

- [Approving changes](../approve-changes.md): who may approve and what each state means.
- [What starts an agent](../agent-triggers.md): what happens to events that repeat or arrive in a flood.
- [Run plugin tools on your server](../Configure/plugin-tools.md): limit what tools may do and keep the audit log.
