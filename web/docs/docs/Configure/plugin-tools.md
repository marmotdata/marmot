---
title: Run plugin tools on your server
description: Limit what plugin tools may do with the runner that comes with Marmot, keep its audit log and know what neither can guarantee.
---

import { TipBox } from '@site/src/components/Steps';

# Run plugin tools on your server

Marmot comes with a runner for [plugin tools](../plugin-tools.md). It's a separate process that the server starts by itself once a pipeline has a tool switched on. It connects only to the server and to the systems of those pipelines. You can also run [a runner of your own](serving-plugins.md) somewhere else.

## Before you start

- The server has an [encryption key](index.md#server). Without one the runner doesn't start.
- `/var/lib/marmot` is on a volume, in Docker and Kubernetes. The policy file and the audit log are kept there.
- If a connection pooler such as PgBouncer sits in front of PostgreSQL, you know the database's own address.

**Settings → Plugins → Tools** shows whether the runner works and what it needs if it doesn't.

## Let people read live data

To let people and agents read a source, such as its logs and metrics, switch on **Let people and agents read live data through this source** when you add the pipeline, or later on its **Tools** tab. A source that answers queries has it only on the **Tools** tab. It switches on every tool that only reads. Changes and events keep their own switches.

A reading tool that comes with a later version of a plugin stays off, even where this switch is on. Switch it on in the list below the switch.

Everyone who can use Ask Marmot, agents and people's own agents over MCP then read with the pipeline's sign-in, whatever they could open in the source themselves. Give that sign-in only what they may all see.

## Which pipelines can have tools

A pipeline can have tools when its plugin has them and it signs in with a stored credential, with [Marmot's identity](../workload-identity.md), with **Connect to GitHub** or with what the server's own environment gives it. These can't use the built-in runner:

| Pipeline | What to do |
| --- | --- |
| It signs in with Marmot's identity and still has a token or password | Remove the token or password |
| It uses a community plugin | There is no way to run its tools here |
| A runner of your own serves it | Name its tools in that runner's policy file |

A pipeline that signs in with Marmot's identity can have tools but no events, because its tokens last 5 minutes and watching needs a sign-in that lasts. Use a stored credential to watch for events.

A pipeline connected with **Connect to GitHub** can have tools that read, but no changes and no events. See [let people and agents read repositories](github-app.md#let-people-and-agents-read-repositories).

The runner serves up to 100 pipelines.

## Limit what tools may do

The policy file is `local-runner-policy.yaml` in the plugins folder, `/var/lib/marmot/plugins` in the container. Marmot writes it the first time the runner starts and never changes it afterwards. The file can only narrow what is switched on in Marmot. If you set `MARMOT_PLUGIN_CACHE_DIR`, the policy file and the audit log are in the folder that holds the cache folder.

This one refuses every delete tool and limits scaling on one pipeline:

```yaml
approvals:
  trust: marmot
  max_age: 15m
  sole_admin: true
  standing: true
defaults:
  approvals: 1
deny:
  - "*/delete_*"
sources:
  prod-cluster:
    tools:
      scale:
        approvals: 2
        params:
          replicas: {min: 1, max: 10}
```

| Key | What it does | Default |
| --- | --- | --- |
| `approvals.max_age` | How long the approvals of one change count, from the first one, at most `1h` | `15m` |
| `approvals.sole_admin` | Let one administrator approve a change of the highest risk when nobody else may | `true` in the file Marmot writes |
| `approvals.standing` | Let people [approve a change in advance](../approve-changes.md#approve-in-advance) | `true` in the file Marmot writes |
| `defaults.approvals` | People who must approve each change, `0` to `2` | `1` |
| `deny` | Tools never to run, as `pipeline/tool`. `*` matches anything | None |
| `sources.<pipeline>` | Rules for one pipeline. It takes the `tools`, `actors`, `origins` and `manifest` keys of the [runner reference](serving-reference.md#sources) | None |

Marmot applies a change to the file within seconds. A mistake in it stops every tool until you fix it, and **Settings → Plugins → Tools** shows the message.

When you rename a pipeline, the rules for its earlier names still apply. After more than 20 names its tools stop. Switch them all off and on again to fix that, which also drops the rules for the earlier names.

### Let small changes run without approval

By default every change waits for a person. To let small changes that an agent or an [AI client](../MCP/index.md) asks for run at once, set:

```yaml
defaults:
  approvals: 0
```

This applies only to tools marked **Small change** that can be undone. Every other change still needs its approvals, and Marmot refuses a file that asks for fewer. To choose single tools, set `approvals: 0` on the tool under `sources` and leave the default at `1`.

A change someone asks for in a chat with Marmot, in Ask Marmot or in Slack, Discord or Telegram, still waits for a person, unless someone [approved it in advance](../approve-changes.md#approve-in-advance).

## Audit log

Marmot keeps two records of what tools did:

- **The change log**, in the database. It holds every request, approval, refusal and result. **History** on a change shows its part.
- **The runner's audit log**, in files under `plugins/audit`. It holds one line for each call the runner received. The database notes the last line of each file.

In both, each entry carries a hash of the one before, so an edited or removed entry shows.

To see who approved one change, [open it under **Changes**](../approve-changes.md#see-who-approved-what).

### Export the change log

There is no button for this. Call the API with a key whose account holds `tool:manage` and `assets:view`:

```bash
curl -fH "X-API-Key: ${MARMOT_API_KEY}" -o changes.jsonl \
  https://marmot.example.com/api/v1/actions/log/export
```

The file holds every entry, oldest first, one JSON object to a line. Each entry says what happened (`kind`), who did it (`actor`) and when. The `proposed` entry of a change says what it does and to which target, and the entries that follow have the same `proposal_id`. To read only part of the log, such as the approvals of one month, use:

```bash
curl -fH "X-API-Key: ${MARMOT_API_KEY}" -o approvals.json \
  -G https://marmot.example.com/api/v1/actions/log \
  -d kind=approved -d limit=100 \
  -d since=2026-12-01T00:00:00Z -d until=2027-01-01T00:00:00Z
```

It returns up to 100 entries, newest first. For the next page, add `-d before=<seq>` with the last entry's number, its `seq`. Changes that ran on an [approval given in advance](../approve-changes.md#approve-in-advance) have the kind `rule_applied`.

### Check that nothing was altered

To check the change log, run this from any machine, signed in with an account that holds `tool:manage`:

```bash
marmot verify --head-file marmot-head.json
```

It says that the log is intact, or names the first entry that was altered. It also notes the log's length and last hash in the file. The next check compares with them, which shows a log that was cut short or rebuilt since. Without a file from an earlier check, a rebuilt log can't be told from the original, so run this regularly and keep the file somewhere other than the database. To check a whole export instead, add `--file changes.jsonl`.

To check the runner's files, run this on the server:

```bash
docker exec marmot marmot ingest verify-audit-log \
  /var/lib/marmot/plugins/audit --with-database
```

When nothing is wrong it says that the audit log is intact and matches what the database recorded. Otherwise it names each file that was edited, cut short or removed.

### When a file is missing or changed

**Settings → Plugins → Tools** then shows **Record of what ran**. Marmot keeps the finding, starts a new file and asks for unused approvals to be given again. This happens when the server's disk is replaced. If yours wasn't, find out who can reach the files.

### What the logs can't prove

- Someone who can write to the database can add a believable entry at the end of the change log, or rebuild all of it.
- Someone who controls the server controls both logs. To keep a record apart from Marmot, copy the audit files to another system or run [your own runner](#use-a-runner-of-your-own).

## Several servers

One server at a time runs the tools, and the others pass requests to it. If it stops, another takes over in about 20 seconds.

- Set [`query.serve.replica_address`](index.md#serving-plugins) on each server to an address the others can reach. They use port 8443, with mutual TLS. The Helm chart sets the address.
- Behind a connection pooler, set `database.direct_host` to the database itself, and `database.direct_port` if the port differs. The runner holds a lock on one connection, which a pooler can't keep.
- Share the plugins folder between servers. Without that, each server has its own policy file, and approvals not yet used must be given again after a takeover.

## Docker

Mount a volume at `/var/lib/marmot`, as the [Docker](../Deploy/Docker.md) and [Docker Compose](../Deploy/Docker-Compose.md) pages do. To edit the policy file, copy it out, change it and put it back:

```bash
docker cp marmot:/var/lib/marmot/plugins/local-runner-policy.yaml .
docker exec -i marmot sh -c \
  'cat > /var/lib/marmot/plugins/local-runner-policy.yaml' \
  < local-runner-policy.yaml
```

The distroless image has no shell, so edit the file in the volume from the host.

If you create the plugins folder yourself, give it mode `755` and the user Marmot runs as. The runner refuses files that others can change.

## Helm

Turn on [plugin storage](../Deploy/Helm.md#plugin-storage) before you rely on the policy file or the audit log. Without it, both are lost when a pod is replaced, and a tool you denied is allowed again. The [plugin tools](../Deploy/Helm.md#plugin-tools) section has the chart's other settings.

## What the runner can't protect against

<TipBox variant="warning" title="Core plugins run without a sandbox">
Marmot's own plugins run as the same user as the server. A compromised one could rewrite the policy file, so treat the file as a guard against mistakes and against what a model asks for.
</TipBox>

- On macOS and Windows, a plugin might read the environment the server was started with, including its secrets. On Linux, only a plugin running as root can.
- The runner holds the credentials of every pipeline with a tool switched on. Give each pipeline an account that can do only what its tools need. For a pipeline that signs in with Marmot's identity it holds none and gets a 5-minute token for each call.

### What redaction covers

Before anything a plugin returns is stored or shown, Marmot removes the pipeline's own credentials: the settings its plugin marks as sensitive and passwords inside URLs. It can miss:

- a secret in a setting the plugin doesn't mark as sensitive;
- a secret under an unusual key, inside a setting that is sensitive as a whole;
- a password that is an everyday word, which can still show in a change's target or its undo;
- secrets in what a tool reads, such as a log line, and in what someone typed.

## Use a runner of your own

Your own runner keeps the credentials, the policy and the audit log on another machine, where Marmot can't change them. Choose it for systems Marmot shouldn't hold credentials for. [Serve queries from your network](../Populating/serve-queries.md) sets one up. Start it with `--allow-tools` and `--audit-log`, and name each tool in its policy file.

To run tools only there, turn off the built-in runner and restart Marmot:

```yaml
plugins:
  local_runner:
    enabled: false
```

## Troubleshooting

| What you see | What to do |
| --- | --- |
| `plugin tools need server.encryption_key to be set` | Set the [encryption key](index.md#server) and restart Marmot. |
| `the database is behind a connection pooler` | Set `database.direct_host` to the database itself. |
| `database.direct_host is not the database Marmot uses` | Point it at the same database as `database.host`. |
| `the local runner's policy file needs fixing` | Correct what the message names. |
| `any user of this machine can move` the folder | Run the `chmod` in the message. |
| **On another server** | This is normal with several servers: another one runs the tools. |

## Next steps

- [Change your systems from Ask Marmot](../plugin-tools.md): switch on your first tool.
- [Approving changes](../approve-changes.md): who approves and what it takes.
- [Runners](serving-plugins.md): how a runner of your own works and what it trusts.
- [Act on a Kubernetes cluster](../Populating/kubernetes-tools.md): the access Kubernetes tools need.
