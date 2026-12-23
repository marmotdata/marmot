The Docker plugin catalogues what runs on a Docker host: compose projects, containers, the images they run, networks and volumes. The host contains them, and a compose project contains its containers. A container is linked to its image, networks and volumes and to the services its compose file says it depends on. It is also linked to a container whose network it borrows, such as a VPN container. So the catalog shows what shares a network and what a change to a volume or image touches.

Stopped containers are included. Images and Docker's built-in networks are included only when a container uses them. If a newer image took the tag of the one a container runs, Docker may no longer list the older one, and the container then has no link to an image. One-off containers from `docker compose run` are left out.

## Before you start

Whoever can reach the Docker socket controls the whole machine, and mounting it read-only doesn't change that. Don't give the socket to Marmot. Run `marmot docker-proxy` next to it instead, a small filter in the same image that mounts the socket and passes on only the calls that read. [Run Marmot with Docker Compose](https://marmotdata.io/docs/Deploy/Docker-Compose) has the lines to add. The Docker endpoint is then `tcp://docker-proxy:2375`.

Another filtering proxy works too if it allows `GET` on `/version`, `/info`, `/containers/json`, `/images/json`, `/networks`, `/volumes`, and on `json`, `logs` and `stats` of a single container.

For a Docker host elsewhere, run the filter on that host and protect its port with TLS and a client certificate. The filter has no sign-in, so never publish its port on a network without that.

With rootless Docker the socket is in your own runtime folder, such as `/run/user/1000/docker.sock`. Mount that file into the filter in place of `/var/run/docker.sock`. It gives control over your user's files and containers rather than the whole machine.

## What Marmot reads and what it leaves out

Marmot stores the names of environment variables and never their values. It doesn't store or show commands, health check commands and their output, or the options of volume, network and log drivers. When a container can't start, Marmot gives the kind of problem and not Docker's own message, because that message repeats the container's settings. Of most labels it stores only the name, because people keep passwords in labels. You can choose labels to show in full in the advanced settings.

Logs are read only when someone asks for them, and Marmot replaces what looks like a password, token or private key. It can't recognise a secret printed in an unusual form, or one that is part of a container name or image tag.

## Naming

Assets are named after the Docker host and then their own name, so a container that is recreated under the same name stays the same asset. The host's name is the machine's own. If two of your Docker hosts share a name, such as a rootless and a regular Docker on one machine, set a host name on one of them.

## Supported versions

Docker Engine 19.03 and later. It is tested with Docker 29. Podman offers the same API and may work, but it isn't tested. Swarm services aren't catalogued.
