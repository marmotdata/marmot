The Docker plugin catalogues what runs on a Docker host: compose projects, containers, the images they run, networks and volumes. The host contains them, and a compose project contains its containers. A container is linked to its image, networks and volumes and to the services its compose file says it depends on. It is also linked to a container whose network it borrows, such as a VPN container. So the catalog shows what shares a network and what a change to a volume or image touches.

Stopped containers are included. Images and Docker's built-in networks are included only when a container uses them. If a newer image took the tag of the one a container runs, Docker may no longer list the older one, and the container then has no link to an image. One-off containers from `docker compose run` are left out.

A volume that nobody named, which Docker calls by 64 random characters, is included only while a container uses it, running or stopped. Those left behind by removed containers are left out, and Marmot's log says how many. If an earlier version cataloged them, the next run removes them, except those someone added something to in Marmot.

## Before you start

Whoever can reach the Docker socket controls the whole machine, and mounting it read-only doesn't change that. Don't give the socket to Marmot. Run `marmot docker-proxy` next to it instead, a small filter in the same image that mounts the socket and passes on a short, fixed list of calls. [Catalog a Docker host](https://marmotdata.io/docs/Populating/docker) has the lines to add. The Docker endpoint is then `tcp://docker-proxy:2375`.

Another filtering proxy works too if it allows `GET` on `/version`, `/info`, `/containers/json`, `/images/json`, `/networks`, `/volumes`, `/events`, and on `json`, `logs` and `stats` of a single container.

For a Docker host elsewhere, run the filter on that host and protect its port with TLS and a client certificate. The filter has no sign-in, so never publish its port on a network without that.

With rootless Docker the socket is in your own runtime folder, such as `/run/user/1000/docker.sock`. Mount that file into the filter in place of `/var/run/docker.sock`. It gives control over your user's files and containers rather than the whole machine.

## What Marmot reads and what it leaves out

Marmot stores the names of environment variables and never their values. It doesn't store or show commands, health check commands and their output, or the options of volume, network and log drivers. When a container can't start, Marmot gives the kind of problem and not Docker's own message, because that message repeats the container's settings. Of most labels it stores only the name, because people keep passwords in labels. You can choose labels to show in full in the advanced settings.

Logs are read only when someone asks for them and shown as the program wrote them, including any secret in them. A secret in a container name or an image tag is stored as it is too.

## Changes

Marmot can restart, stop and start containers, and each change waits for approval. This is off until you start the filter with `--level lifecycle`, list the containers in the pipeline's settings and switch the tools on. [Act on Docker containers](https://marmotdata.io/docs/Populating/docker-tools) shows how, and how to hear when a container stops, crashes or turns unhealthy.

Marmot never changes a container labelled `marmot.tools=false`, nor one it relies on, such as its own and its database's.

## Naming

Assets are named after the Docker host and then their own name, so a container that is recreated under the same name stays the same asset. The host's name is the machine's own. If two of your Docker hosts share a name, such as a rootless and a regular Docker on one machine, set a host name on one of them.

## Supported versions

Docker Engine 19.03 and later. It is tested with Docker 29. Podman offers the same API and may work, but it isn't tested. Swarm services aren't catalogued.
