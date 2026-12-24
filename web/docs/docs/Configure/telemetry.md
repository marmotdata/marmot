---
sidebar_position: 99
title: Telemetry
description: What anonymous telemetry a self-hosted Marmot sends and how to turn it off.
---

# Telemetry

A self-hosted Marmot sends anonymous telemetry once a day so we can see how it's used and where to focus. It's on by default, and you can turn it off at any time.

## What's sent

- A random install ID, not tied to any person or organisation
- The Marmot version, operating system, architecture and Go version
- How it's deployed: Kubernetes, Docker or the binary
- Uptime and when the report was sent
- Counts: assets, users, lineage edges and runs per plugin. The [sample company](./index.md#sample-company) is left out of the counts of assets, lineage edges and runs. Only the core plugins that ship with Marmot are named. Runs of community plugins are counted together as `community_other`, and runs of any other plugin or source, such as one you built yourself or a name a client sent, together as `other`
- The ID and version of each enabled community plugin that the public plugin registry at `https://plugins.marmotdata.io` lists, such as `kelp-data/warehouse` at `0.2.0`. The registry turns these into the install counts it shows. The version is left out when it is not one the registry lists. A plugin approved from an image the registry doesn't list, or read from a registry you run yourself, is never named
- Counts of lookups (asset, lineage, glossary term and data product views) by where they came from: the web UI, the API, the CLI, an SDK or MCP

## What's never sent

- Hostnames, IP addresses or domain names
- Asset names, descriptions or metadata values
- Names, email addresses or anything else that identifies a person
- Connection strings or credentials
- Query text or API request bodies
- Anything that identifies your organisation

## Community plugin install counts

An install counts towards a plugin once it reports that plugin on at least 2 days in 30. From then on the telemetry service keeps a keyed hash of the install ID for that plugin, with no expiry, so the registry can show a total of every install that has ever counted. The service keeps nothing else with the hash. The registry shows only a rounded figure: `10+`, `50+`, `100+`, `500+` or `1k+`. A plugin with fewer than 10 such installs shows no figure. The figure orders the listing and is never a sign that a plugin is safe.

## Turn it off

In `config.yaml`:

```yaml
telemetry:
  enabled: false
```

With the Helm chart:

```yaml
config:
  telemetry:
    enabled: false
```

Or with an environment variable:

```bash
MARMOT_TELEMETRY_ENABLED=false
```

## Next steps

- [Configuration reference](index.md): the telemetry endpoint and interval settings.
