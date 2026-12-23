The Unraid plugin shows the disks, shares, containers and virtual machines of an Unraid server, and which containers use which share. Its tools tell an assistant whether the array has a problem, what is nearly full and which containers are stopped or have an update.

## Before you start

Marmot needs an API key that can only read. Unraid 7.2 and later have the API built in.

1. Sign in to Unraid and open [this link](http://tower.local/Tools/ApiKeyAuthorize?name=Marmot&description=Lets%20Marmot%20read%20this%20server&scopes=info:read_any,array:read_any,share:read_any,docker:read_any,vms:read_any,vars:read_any). If your server isn't at `tower.local`, put its own address there.
2. Check that the page lists the six permissions named below, create the key and copy it.
3. In Marmot, add an Unraid pipeline, enter the address and the key, and run it.

Then open the server in the catalog to see what is on it.

The key may read these and change nothing: `INFO`, `ARRAY`, `SHARE`, `DOCKER`, `VMS` and `VARS`. `VARS` is where Unraid says whether the array is started and how many disks are missing or can't be mounted. You can also make the key yourself under **Settings**, **Management Access**, **API Keys**. The role `VIEWER` works too, but it can also read logs and settings that Marmot doesn't need.

Enter the address as your browser shows it. With `http` the key crosses your network unprotected. With `https` and a certificate that Unraid made itself, the first connection test shows a fingerprint. Compare it with the one the command in the message shows on your server, then enter it as the certificate fingerprint.

## Supported versions

- From Unraid 7.2, everything here works except updates.
- From Unraid 7.2.5, Marmot also shows which containers have an update.
- Before 7.2, the API comes with the plugin Unraid Connect. Marmot isn't tested with that.

## When a part can't be read

A run warns and names the part when the key may not read it, when Docker or VM Manager is off, or when the array isn't started. The catalog keeps what it knew about that part, and everything else is brought up to date. If you don't use virtual machines, for example, add `vms` to the parts to leave out in the advanced settings. That ends the warning and takes the part out of the catalog.

An older Marmot can't keep a part. There the run fails with the same reasons, and nothing is removed.

## Containers and the Docker plugin

Unraid's containers are Docker's, so this plugin gives them the names the Docker plugin uses. If you also have a Docker pipeline for the server, both describe the same containers: you see each one once, and where the two differ the Docker plugin counts. It adds images, networks, volumes and compose projects, which Unraid's API doesn't tell or Marmot doesn't ask for.

This works when Docker calls the machine by the server's name, as it normally does. If you see every container twice, set the host name in the advanced settings of the Docker pipeline to the name of your server. If the two pipelines have different zones, enter the Docker pipeline's zone here.

## What Marmot can't tell

- Unraid doesn't say how much a share holds. The space shown for a share is what is left on all the disks it may use.
- SMART results and the health of a pool's file system aren't read. Unraid shows both itself.
- Unraid's API leaves out a disk that is missing. Marmot sees from a count that one is gone from the array, but not which. A disk missing from a pool isn't in any count, so look at Unraid's **Main** page for that. If the only parity disk goes missing, it looks the same as a server without parity, and Marmot says so.
- A container with a folder above the shares, such as `/mnt/user`, can use all of them, and Marmot can't tell which it does. It isn't linked to them in the catalog, but the tools name it.
- Temperatures are compared with the limits Unraid comes with: 45 °C for hard disks and 60 °C for SSDs. Your own limits aren't in the API.

Marmot never asks for a container's command, labels or environment, serial numbers, comments or logs. Disks are named by their place, such as `disk1`, so a new disk in the same place stays the same asset.
