---
title: Catalog a Docker host
description: Let Marmot read the containers on a machine through a small filter, without giving it the Docker socket.
---

import { Steps, Step } from '@site/src/components/Steps';

# Catalog a Docker host

See what runs on a machine: its compose projects, containers, images, networks and volumes, and what depends on what. Marmot reads them through `marmot docker-proxy`, a small filter that passes on a short, fixed list of calls. The filter connects to Docker, and Marmot connects to the filter.

## Before you start

- Marmot runs on the machine with [Docker Compose](../Deploy/Docker-Compose.md).
- You can create pipelines (`ingestion:manage`).

## Set it up

<Steps>
<Step title="Start the filter">

Whoever controls the Docker socket controls the whole machine, so only the filter gets it and Marmot doesn't. Save this as `docker-compose.override.yaml` next to your Compose file:

```yaml
services:
  marmot:
    networks: [default, docker]

  docker-proxy:
    image: ghcr.io/marmotdata/marmot:latest
    command: ["docker-proxy", "--listen", "docker-proxy:2375"]
    restart: unless-stopped
    read_only: true
    cap_drop: [ALL]
    security_opt: ["no-new-privileges:true"]
    group_add: ["${DOCKER_GID}"]
    volumes:
      - /var/run/docker.sock:/var/run/docker.sock
    networks: [docker]

networks:
  docker:
    internal: true
```

Add the group that owns the socket to `.env` and start the filter. With Docker Desktop, set `DOCKER_GID=0` instead:

```bash
echo "DOCKER_GID=$(stat -c '%g' /var/run/docker.sock)" >> .env
docker compose up -d
```

</Step>
<Step title="Add the source">

On **Plugins**, select **Add plugin**, choose **Docker** and give the pipeline a name, such as `home-server`.

</Step>
<Step title="Enter the endpoint and run it">

Under **Configure**, enter `tcp://docker-proxy:2375` as the **Docker endpoint**. Nothing else is needed. Continue to the end and select **Create pipeline**. The first run starts by itself.

</Step>
<Step title="Look or ask">

Open **Discover** to see the host with everything on it. If [Ask Marmot](../ask-marmot.md) has a model connected, ask it something:

```text
What runs on my Docker host, and what shares a network with jellyfin?
```

</Step>
</Steps>

## Connect the databases it finds

After a run, the first step of **Add plugin** starts with the databases, queues, BI tools and Airflow among the running containers, under **Found, not connected**. Select one to open its settings with the address filled in. **Ignore**, in the row's menu, removes it from the list for everyone. You see the list if you can create pipelines and see assets.

Marmot connects to nothing until you do. It leaves a container out when it is unsure what runs in it or can't reach it: its port isn't published and it shares no network with Marmot, or the port is bound to `127.0.0.1` on a Linux machine where Marmot runs in a container. It also leaves Kafka out when Marmot runs in a container, because most brokers then send Marmot on to an address it can't reach.

If you start Marmot with `docker run` on Linux, add `--add-host host.docker.internal:host-gateway`. Without it, Marmot can't reach the ports other containers publish on that machine. The Compose files in these docs already include it.

## What the filter lets through

Through the filter Marmot can see containers, images, networks, volumes, events, logs and statistics. Nobody can create a container, run a command in one or read its files through it. The values of environment variables are removed before they reach Marmot. Logs, labels, names, ports and mount paths pass as they are, including any secret in them.

The filter has no sign-in, so don't publish its port or add other containers to the `docker` network. On Linux, every user of the machine can also reach a container's port. If others sign in there, have the filter listen on a socket in a volume only it and Marmot share, with `--listen unix:///var/lib/marmot/docker.sock`.

To leave the logs out as well, add `"--level", "catalog"` to the filter's command. Of labels it then passes only the names, and the values of a few well-known ones, so **Labels to show** has no effect.

## Stop sharing Docker

If you said yes when Marmot asked whether it may see what runs in Docker, take it back with this in Marmot's folder, normally `~/marmot`:

```bash
printf '\nMARMOT_SEES_DOCKER=\n' >> .env && docker compose up -d
```

This removes the filter and switches the pipeline off. If you set up the filter yourself, take it out of `docker-compose.override.yaml`, run `docker compose up -d --remove-orphans` and delete the pipeline. What Marmot cataloged stays until you delete it.

## Rootless Docker

Mount your own socket into the filter in place of the machine's:

```yaml
    volumes:
      - /run/user/1000/docker.sock:/var/run/docker.sock
```

Inside a rootless container the socket's group has another number than on the machine. Read it there and put it in `.env` as `DOCKER_GID`:

```bash
docker run --rm -v /run/user/1000/docker.sock:/s alpine stat -c '%g' /s
```

## Troubleshooting

| What you see | What to do |
| --- | --- |
| `Docker does not answer at tcp://docker-proxy:2375` | Check that the filter runs with `docker compose ps`, and that `marmot` is on the `docker` network. |
| `the filter in front of Docker got no usable answer from it` | The filter may not use the socket. Check `DOCKER_GID` in `.env`. |
| `the endpoint does not allow` a call | You use another proxy. Allow the calls that [the plugin's page](https://plugins.marmotdata.io) lists. |
| `what answers there is not Docker` | Check the port. |

## Next steps

- [Act on Docker containers](docker-tools.md): read logs, restart containers and hear when one breaks.
- [Read pipeline runs](runs.md): check a run worked and find out why one failed.
