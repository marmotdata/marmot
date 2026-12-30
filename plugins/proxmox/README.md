The Proxmox VE plugin catalogues the nodes of a Proxmox VE server or cluster, the virtual machines and containers on them, and their storages. A node contains its guests and storages. A guest is linked to each storage that holds one of its disks, and a linked clone to its template. So the catalog shows what runs where and what a full or broken storage would take down.

If a Marmot pipeline also reads the Docker inside a guest, the guest is linked to it. You can then follow a Docker container down to the machine it runs on.

## Before you start

Marmot needs an API token that can only read. In the Proxmox web interface:

1. Open **Datacenter**, **Permissions**, **API Tokens** and select **Add**. Choose the user `root@pam`, enter `marmot` as the token ID and leave **Privilege Separation** ticked. Copy the secret, which Proxmox shows once.
2. Open **Datacenter**, **Permissions** and select **Add**, **API Token Permission**. Choose the path `/`, the token and the role `PVEAuditor`, and leave **Propagate** ticked.

Or run this in the shell of a node, and copy the value it prints:

```bash
pveum user token add root@pam marmot --privsep 1
pveum acl modify / --token 'root@pam!marmot' --role PVEAuditor
```

With privilege separation the token has only the rights of that role, whatever its user may do. A token that can do more also works, and Marmot warns about it in its log and in the status of the nodes. Any other user works too, if that user has the role as well.

In Marmot, enter the address of a node and the secret. Most Proxmox servers use a certificate they made themselves, which Marmot can't check. The connection test then shows the certificate's fingerprint. Compare it with the one in Proxmox under your node, **System**, **Certificates**, and paste it into the form. Marmot sends the token only after the certificate matches. When the certificate is renewed, the run fails and shows the new fingerprint.

## Links to Docker

Marmot finds the Docker host inside a guest by its host name. A container has it in its settings. A virtual machine needs the [QEMU guest agent](https://pve.proxmox.com/wiki/Qemu-guest-agent), installed in it and switched on in its options, and has to be running. Without the agent there is no link and Marmot doesn't guess from the machine's name in Proxmox. If two guests have the same host name, neither is linked. Marmot can't compare a virtual machine that isn't running, or any guest on a node that is off.

If your Docker pipeline has a host name or zone of its own, the names have to match. The zone of the Docker pipeline can be set in the advanced settings.

## What Marmot leaves out

Marmot doesn't keep or show the notes on guests, snapshots and backups, cloud-init users, passwords and keys, or the environment and start command of a container. Proxmox shows backups only to a token that may also make them, so Marmot can't tell you when a guest was last backed up. It reads whether a backup job covers the guest and how the last backup runs on its node ended.

When a task failed, Marmot gives the kind of problem and not Proxmox's own text, because that text can repeat settings.

A guest or storage the token has no rights on is left out. To keep a guest out of Marmot, give the token the role `NoAccess` on `/vms/<number>`. A run fails if the token has no rights on all of `/vms` or `/storage`, because that looks the same as if everything was removed.

## When a node is off

When a node of the cluster is off or out of reach, the run reads the others and ends with a warning that names it. Marmot keeps what it knew of that node, its guests and its own storages, which is when you need it. The same goes for a guest whose state Proxmox doesn't know. Whatever you remove from that node meanwhile stays in the catalog until the node is back. A node you remove from the cluster leaves the catalog at the next run, once Proxmox lists no guests on it any more. To leave a node out for good, enter it in the advanced settings.

## Start, shut down and restart guests

Marmot can start, shut down and restart virtual machines and containers, and each change waits for approval. This takes a second token that may do only that, on the guests you choose:

```bash
pveum role add MarmotTools --privs VM.PowerMgmt
pveum user token add root@pam marmot-tools --privsep 1
pveum acl modify /vms/101 --token 'root@pam!marmot-tools' --role MarmotTools
```

Repeat the last line for each guest. In Marmot, enter the token as `root@pam!marmot-tools=<secret>` under **Tools** in the pipeline's settings, and switch the changes on in its **Tools** tab.

Marmot never stops a guest by force. One that doesn't shut down within about a minute is left running. A container is restarted in two steps, so it stays down if Marmot itself is stopped between them. It never changes a guest with the tag `marmot-protect`, one that Proxmox's high availability looks after, or the one Marmot runs in. If it can't tell which one that is, it asks you to enter the number. If this pipeline runs on a runner of your own, enter it yourself, because a runner can't see where Marmot runs. Marmot doesn't know which guest holds its database, your router or your DNS, so give the token no rights on those or tag them.

## Hear when something goes wrong

Switch on **Virtual machine or container in trouble** to start an agent when a guest has been down for 5 minutes and nobody asked Proxmox to stop it, or when a backup fails. Proxmox can't tell a crash from a shutdown inside the guest, so you hear of that too. You don't hear of a guest that went down with its node or while Marmot couldn't reach Proxmox.

## Naming

A guest is named after the cluster and its number, so it stays the same asset when it is renamed or moves to another node. If Proxmox gives the number of a removed machine to a new one of the same kind, that also stays the same asset. A node that is alone gives its own name in place of the cluster's. When you later make a cluster of it, set **Name in the catalog** to the old name to keep the guests' assets.

Two separate servers whose nodes have the same name, such as `pve`, would share their assets. Give each its own **Zone**.

On LVM-thin storage Proxmox doesn't record which template a linked clone came from, so that link is missing there.

## Supported versions

Proxmox VE 9. On Proxmox VE 8 the role `PVEAuditor` can't ask the guest agent, so virtual machines have no host name, addresses or link to Docker.
