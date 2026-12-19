---
title: Community plugins
description: How Marmot verifies, approves and sandboxes plugins published by people outside the Marmot project, and what a community plugin can and can't do.
---

import { TipBox } from '@site/src/components/Steps';

# Community plugins

<TipBox variant="warning">

Community plugins are published by their authors, not the Marmot project. The Marmot project does not review, maintain or support them and is not responsible for what they do. Marmot checks each release's signature and runs it in a sandbox, but read its permissions and source before you install it.

</TipBox>

Community plugins are plugins published by people outside the Marmot project, each from its own GitHub repository, and installed by `<owner>/<name>`. An administrator approves each one at an exact version, and Marmot runs it in a sandbox that lets it do only what it declared. Marmot connects out to the plugin registry to read its listing and to the plugin's OCI registry to download it; neither ever connects to Marmot. The plugin itself opens no connection: Marmot opens each one for it, out to the hosts its permissions name, and nothing connects in to the plugin. [Install community plugins](../Configure/install-community-plugins.md) covers setting them up, and [Create a community plugin](../Develop/create-community-plugin.md) covers publishing one.

## How it works

1. The author releases a version by pushing a tag. The release workflow builds a binary per platform and pushes them to the repository's GitHub Container Registry as one image. It signs the image keyless with Sigstore, as that repository's workflow building that tag. The image carries the plugin's `marmot-plugin.yaml`, which declares what it may do.
2. The [plugin registry](https://plugins.marmotdata.io) finds repositories with the `marmot-plugin` topic, checks each release without running it and lists the ones that pass.
3. An administrator reviews a plugin in **Settings**, **Plugins**, **Community** or with `marmot plugins install`. The review shows who publishes it, that its signature verified and, in plain words, every host it may connect to, every file it may open and everything it may do.
4. Approving it approves exactly that image digest and those permissions. Marmot downloads the binary, checks it against the signed image and checks that the binary declares the same permissions.
5. Each call starts the plugin in the sandbox. A pipeline's owner confirms any private endpoint or local path its settings name, once, when saving the pipeline.

## Tiers

| Tier | What it is |
| --- | --- |
| Official | A core plugin built and released by the Marmot project. It runs unsandboxed, like Marmot itself |
| Community | A plugin the registry lists because its releases passed the registry's checks |
| Unlisted | A plugin installed from its image and the GitHub repository that signs it, which the registry doesn't list |

A community or unlisted plugin's ID always has an owner in front of its name, so it can never take a core plugin's ID.

## Trust and listing

A listing says that a release is signed by the repository's own release workflow, built from its tag, and carries a valid manifest that matches every binary. It says nothing about what the code does: nobody reviews community plugin code. The sandbox is what keeps a plugin to its declaration, and the administrator decides whether that declaration is acceptable.

The review and the registry flag what deserves a second look:

- the publisher's first plugin was listed less than 30 days ago
- the name is one letter away from a built-in plugin, or contains "official", "verified" or "Marmot"
- a network rule covers every host under a domain
- the plugin isn't listed, so you are trusting its repository directly

A new version that asks for more than the approved one, such as a new host or a new capability, needs a new review that shows only what it adds. A version that asks for nothing more updates in one step.

The Marmot project can withdraw a plugin for everyone through the signed plugin index. When it blocks a version or a publisher, Marmot disables the plugin, stops its running processes and records why. An advisory or a delisting is recorded and changes nothing else.

## The sandbox

Each call runs the plugin in a sandbox on the machine that runs it: the Marmot server, the CLI or a Kubernetes Run pod.

| Platform | Sandbox |
| --- | --- |
| Linux 5.13 or later | Landlock and seccomp with no new privileges, at level `restricted`; with user namespaces too, at level `namespaces` |
| macOS | The system's own sandbox (Seatbelt), at level `seatbelt` |
| Windows | None of its own. Run Marmot in its Docker image, which has the Linux sandbox |

Marmot runs a self-test of the sandbox at startup and refuses to turn community plugins on where it fails.

In the sandbox a plugin:

- sees only its own binary, a scratch directory and, read-only, the system's shared libraries
- opens a local file or directory only when a `files` rule names the setting that holds it and the pipeline's owner confirmed the path
- gets an empty environment, so none of Marmot's variables, credentials or tokens
- has no network of its own: Marmot opens each connection for it after checking the host and port against its `network` rules, and resolves each name itself. A plugin that declares `any_public_host` may connect to any public address
- reaches a private, local or loopback address, or a Unix socket, only after the pipeline's owner allows it for that pipeline
- never reaches a link-local or cloud metadata address, or Marmot's own API, database and search backend
- can't trace, signal or read the memory of other processes, or change their limits or priority

TLS runs inside the plugin, so Marmot sees which hosts it connects to and how much it sends, never what. Every connection, refusal and DNS question is recorded on the run.

## What a community plugin can do

A community plugin returns assets and lineage. Anything more is a capability it declares, which the review lists and Marmot enforces:

| Capability | It |
| --- | --- |
| `documentation`, `statistics`, `run_history` | Adds documentation, statistics or run history to the assets it discovered itself |
| `glossary` | Creates glossary terms |
| `zone_bindings` | Tells Marmot which zone the hosts it connected to in that run belong to |
| `query` | Runs queries against the systems you connect it to, under the caller's data access permissions |
| `tools` | Adds tools that AI agents can call, under the caller's own permissions |
| `triggers` | Starts runs of its own pipelines when something changes in the systems it watches |
| `workload_identity` | Signs in to the hosts it connects to as the Marmot pipeline that runs it |

A plugin can also ask Marmot to run a [sign-in](../Develop/add-sign-in.md) for it, with OAuth, GitHub or an AWS role, and receives only a short-lived token. Its assets rank below those of the system's own plugin, so where both describe an asset the owning plugin's description and schema win. A community plugin can't move or remove assets another pipeline owns.

## Limits

Every run is held to limits that stop a plugin that runs away, never one that does a large job. When a run passes one, it fails as a whole, nothing is written and the error names the setting that raises it.

| Limit | Default |
| --- | --- |
| Memory per process | 8 GiB |
| Processes and threads | 1024 |
| Scratch directory | 256 MiB |
| One run | 24 hours |
| One result | 256 MiB, 1,000,000 assets and 2,000,000 lineage edges |
| Network per run | 2048 connections, 128 open at once and 16 GiB |
| Time between runs of one pipeline | 10 seconds |

An operator changes them under [`plugins.community.limits`](../Configure/index.md#community-plugins).

With a delegated cgroup the kernel holds each plugin process to its memory and process limits exactly. Without one they are [best-effort](../Configure/install-community-plugins.md#best-effort-limits): Marmot stops a plugin for what it can measure, and the console says so.

## Limitations

- Marmot doesn't ask a community plugin for a data preview.
- The review says a plugin adds tools for AI agents without naming each tool.
- On Windows, community plugins run only in Marmot's Docker image.
- At level `restricted`, a plugin shares the machine's abstract Unix socket names. It can't connect to a socket, but it can claim a name before the program that uses it. Run Marmot where user namespaces are available, at level `namespaces`, to give each plugin names of its own.
- In a Kubernetes Run pod, the node must pass the sandbox self-test. The operator creates no NetworkPolicy for Run pods; see [Install community plugins](../Configure/install-community-plugins.md#run-community-plugins-in-kubernetes).

## Next steps

- [Install community plugins](../Configure/install-community-plugins.md): turn them on, approve one and run it.
- [Create a community plugin](../Develop/create-community-plugin.md): publish your own.
- [Plugin manifest reference](../Develop/plugin-manifest-reference.md): every permission a plugin can declare.
