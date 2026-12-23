The Tailscale plugin catalogues your tailnet: every device on it, the routes and exit nodes the devices offer, and the access policy. The catalog then shows which devices you have, when each one has to sign in again and who may reach what. A tailnet contains its devices and its policy.

If a Marmot pipeline also reads a Docker host or a Proxmox VE node, the machine is linked to its device in the tailnet.

## Before you start

Marmot needs an OAuth client that can only read. You have to be an Owner, Admin or IT admin of the tailnet to make one.

1. Open the [Trust credentials](https://login.tailscale.com/admin/settings/trust-credentials) page of the Tailscale admin console, select **Credential** and then **OAuth**.
2. Select **Read** for these three scopes, and nothing else: `devices:core:read`, `devices:posture_attributes:read` and `policy_file:read`.
3. Select **Generate credential** and copy the client ID and the client secret. Tailscale shows the secret once.
4. In Marmot, enter both and run the pipeline.

Tailscale requires the posture scope wherever the policy scope is used. The client belongs to the tailnet and doesn't expire. An API access token doesn't work here, because it can do everything its owner can.

If the client can do more than this, the run still succeeds and the tailnet's page in Marmot says what to take away. Without the policy scope, Marmot still catalogues the devices. The page of the access policy then says which scope is missing.

If you replace the client with one that lacks the policy scope, the policy keeps its page in Marmot but loses its rules there.

## Links to your machines

Marmot matches a device to a Docker host or a Proxmox VE node by the machine's host name. There is no link in these cases:

- Two devices have the same host name.
- You gave the device another host name with `tailscale set --hostname`.
- Docker reports a host name with a domain, such as `nas.example.com`, because Tailscale reports only `nas`. Set the host name in the Docker pipeline to `nas`.
- Tailscale runs in a container that has a host name of its own.

If those pipelines have a zone, enter it in the advanced settings here.

## Who may reach what

The policy's page lists each rule in words. To answer whether your phone can reach your NAS, an agent has Tailscale test the policy for the two devices and a TCP port. The answer is about the policy alone, so a device can be allowed and still be offline. For a device that somebody shared with you from another tailnet, Marmot can't tell, because that tailnet's own policy decides.

An agent can also have Tailscale check a new policy file before you use it. Tailscale runs the file's tests, and Marmot shows which rules, groups and hosts it changes and warns when access may get wider. Marmot has no way to save the file. It can check a file of up to 64 KiB. Save a file from Windows with Unix line endings (LF) first, or Marmot refuses it.

A policy file with neither the section `acls` nor `grants` lets everyone reach everything. Tailscale doesn't say what holds when a file has only `grants`, so Marmot says that it can't tell. To allow nothing beyond your rules, keep `acls` and leave it empty.

When a rule also asks something of the device itself, such as its operating system, Marmot may answer that it can't tell.

## What Marmot reads and leaves out

Marmot stores the sign-in name of each device's owner, and the names that stand in your access rules. It doesn't store who is in a group. An agent that checks a policy change does see which members it adds or removes.

Device keys, serial numbers and public addresses are never read. Comments in the policy file and the settings of applications, nodes and postures can hold secrets, so Marmot never shows them. When an agent checks a change, Marmot names the section that differs. It mentions comments only when nothing else differs. For the same reason it gives Tailscale's error messages in its own words.

The Tailscale API doesn't tell what a device publishes with Serve or Funnel, so Marmot can't show that.

## Naming

A device is named after its Tailscale ID, so it stays the same asset when you rename it. If you remove a device and add it again, it is a new one. The tailnet is named after its DNS name. When you change that, set **Name in the catalog** to the old name to keep the same assets.
