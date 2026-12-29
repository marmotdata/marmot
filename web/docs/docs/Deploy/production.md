---
title: Run Marmot in production
description: A checklist for moving a self-hosted Marmot from a trial to production, from the encryption key and database backups to sign-in, monitoring and upgrades.
---

import { Tabs, TabPanel, TipBox } from '@site/src/components/Steps';

# Run Marmot in production

Work through this checklist before people rely on a self-hosted Marmot. Every install method takes the same settings, as YAML keys or `MARMOT_` environment variables; where Helm or Docker Compose differ, the item shows both.

## Before you start

- Marmot runs with [Docker Compose](Docker-Compose.md), [Docker](Docker.md), [Helm](Helm.md) or [the binary](CLI.md).
- You can set environment variables or secrets for the Marmot server.
- You know the address people will use, such as `https://marmot.example.com`.

## Pin the version

Run a release tag, not `latest`, so a restart never upgrades Marmot behind your back. Images are published as `ghcr.io/marmotdata/marmot:<version>`, such as `0.14.0`, and as `<major>.<minor>`, such as `0.14`. The Helm chart runs the version it was released with unless you set `image.tag`.

## Set and back up the encryption key

Marmot encrypts what would let someone act on your behalf with `server.encryption_key`. That covers pipeline credentials, webhook URLs, the session signing key, the GitHub App's credentials and the [workload identity](../Configure/workload-identity.md) signing keys. Without a key, Marmot refuses to create or edit pipelines unless you set `server.allow_unencrypted`. Never set it in production.

The [Docker Compose](Docker-Compose.md) setup has Marmot make the key itself and keep it in a file on a volume, with [`server.encryption_key_file`](../Configure/index.md#encryption-key-file). Keep that, or manage the key in your own secret store. To do that on a new install, generate a key:

```bash
marmot generate-encryption-key
```

Then give it to the server from a secret:

<Tabs items={[
{ label: "Helm", value: "helm" },
{ label: "Docker Compose", value: "compose" }
]}>
<TabPanel>

The chart generates a key into the Secret `<release>-encryption-key` unless you bring your own. For production, create the Secret yourself, next to your other secrets:

```yaml
config:
  server:
    autoGenerateEncryptionKey: false
    encryptionKeySecretRef:
      name: marmot-encryption
      key: encryption-key
```

</TabPanel>
<TabPanel>

Pass it as an environment variable read from your `.env` file or secret manager, and remove `MARMOT_SERVER_ENCRYPTION_KEY_FILE`:

```yaml
services:
  marmot:
    environment:
      MARMOT_SERVER_ENCRYPTION_KEY: ${MARMOT_ENCRYPTION_KEY}
```

</TabPanel>
</Tabs>

<TipBox variant="warning" title="Keep a copy of the key outside the server">
If the key is lost or changes, Marmot won't start, because it can't read the session signing key, and every stored pipeline credential has to be entered again. Store a copy in your password manager or secret manager, apart from the database backups.
</TipBox>

[Lost encryption key](../Configure/index.md#lost-encryption-key) explains how to recover when the key is lost.

## Use a managed PostgreSQL

Marmot keeps everything in PostgreSQL 15 or later. A managed database, or [CloudNativePG](Helm.md#database) on Kubernetes, gives you failover and snapshots. The embedded PostgreSQL in the Helm chart and the `postgres` container in the Compose file are for trials only.

Point Marmot at the database with TLS, and keep the password in the environment:

```yaml
database:
  host: db.internal
  port: 5432
  user: marmot
  name: marmot
  sslmode: require
```

```bash
MARMOT_DATABASE_PASSWORD=${PG_PASSWORD}
```

With Helm, set the same keys under `config.database` and read the password from a Secret with `passwordSecretRef`.

Each replica opens up to `database.max_conns` connections, 50 by default and 100 in the Helm chart. Keep replicas multiplied by `max_conns` below the database's `max_connections`, or put a pooler such as PgBouncer in front of it.

## Back up the database

A restore needs 2 things: the PostgreSQL database and the encryption key it was written with. Plugins are downloaded again when Marmot starts, so they don't need a backup. Use your managed provider's snapshots and point-in-time recovery, or `pg_dump`:

```bash
pg_dump --format=custom --file=marmot.dump \
  "postgres://marmot@db.internal:5432/marmot?sslmode=require"
```

To restore, stop Marmot, restore into an empty database, not one a new Marmot has already started on, and start Marmot with the same encryption key:

```bash
pg_restore --no-owner --dbname=marmot marmot.dump
```

Practise a restore once before you need it. If you use Elasticsearch, rebuild its index after a restore with **Settings → System → Reindex search**.

## Serve over HTTPS

Set `server.root_url` to the address people use, because Marmot builds its sign-in callback URLs from it:

```yaml
server:
  root_url: https://marmot.example.com
```

Terminate TLS at your load balancer or ingress, or let Marmot serve it with a certificate; see [TLS](../Configure/tls.md). Plugins, the CLI and agents send API keys to this address, so never run production over plain HTTP.

## Lock down sign-in

Don't put a new Marmot on the internet before it is set up. It has one account, `admin`, and for the first 30 minutes whoever opens Marmot first can choose its password. Set the [first password](../Configure/access-control.md#the-first-password) before you start it, and nobody else can. A Marmot set up by an earlier release starts with the password `admin`, so change it if nobody has.

Then:

- Connect your identity provider with [single sign-on](../Configure/Authentication/index.md), so people join and leave Marmot as they join and leave your company.
- Leave [anonymous access](../Configure/anonymous-access.md) off (`auth.anonymous.enabled: false`, the default) unless the whole catalog is meant to be public on your network.
- Turn on `rate_limit.enabled`, which limits password sign-in to 10 attempts a minute per caller. Each replica counts on its own.

## Choose a search backend

PostgreSQL search needs nothing else to run. Add [Elasticsearch](../Configure/elasticsearch.md) only when people need fuzzy matching across metadata, documentation and schemas, because it's one more system to run.

## Monitor health and metrics

Marmot answers 3 health endpoints on its main port, without authentication:

| Endpoint | Answers |
| --- | --- |
| `/livez` | `200` whenever the process is up. Use it for liveness |
| `/readyz` | `200` once plugins have loaded, `503` with `Retry-After` until then. Use it for readiness and load balancer checks |
| `/health` | The same as `/livez` |

The Helm chart already probes `/livez` and `/readyz`. With Docker Compose, add a health check:

```yaml
services:
  marmot:
    healthcheck:
      test: ["CMD", "wget", "-q", "--spider", "http://localhost:8080/readyz"]
      interval: 10s
      timeout: 5s
      retries: 30
```

Turn on Prometheus metrics with `metrics.enabled`, served on port 9090 at `/metrics`. That port has no authentication, so keep it on your internal network. [Monitoring and metrics](../metrics.md) covers the Helm chart's `ServiceMonitor`.

## Size the server

The Helm chart requests 500m CPU and 512 MiB of memory for each replica, with limits of 2 CPUs and 2 GiB. Start there and adjust from the metrics.

Marmot downloads a plugin the first time a pipeline, a run or **Install** needs it, and downloads the installed set again when it starts. Every plugin together takes about 5 GB of disk, so the chart limits each replica to 6 GiB of ephemeral storage and requests 1 GiB. To download plugins at startup, before anyone asks for them, set [`plugins.preinstall`](../Configure/index.md) (`MARMOT_PLUGINS_PREINSTALL`) to a list of ids, or to `all`.

Keep the plugins on a volume so a restart doesn't download them again:

- **Helm:** set `plugins.persistence.enabled: true`. A single replica without autoscaling can use the default `ReadWriteOnce` volume; several replicas need a `ReadWriteMany` storage class. See [plugin storage](Helm.md#plugin-storage).
- **Docker and Docker Compose:** mount a named volume at `/var/lib/marmot`, which holds `/var/lib/marmot/plugins` in the Alpine and distroless images alike; see [Docker](Docker.md). After upgrading from a release that kept plugins under the home directory, Marmot downloads them again once. A server without internet access installs plugins from a mirror set in `plugins.registry`; see [plugin updates](../Configure/plugin-updates.md#trust-and-air-gapped-installs).

## Plan upgrades

Marmot runs its database migrations when it starts, so to upgrade, replace the binary or image. Before each upgrade:

1. Read the release notes, and any upgrade page such as [Upgrade to 0.13](upgrade-0.13.md).
2. Take a backup, because some upgrades rewrite data that an older release can't read.
3. If the release is the first to encrypt the [session signing key](../Configure/index.md#session-signing-key), stop every old replica at once, because the two reject each other's sessions. With Helm, set the update strategy for that upgrade; see [Helm](Helm.md#upgrades).

A server pointed at an empty database, for example because a volume was lost, counts as a new Marmot. Keep `MARMOT_AUTH_ADMIN_PASSWORD` set and no stranger can choose the password there.

Migrations only add to the schema, so the previous release still runs against an upgraded database. You can roll back the image without a restore, unless the release notes say otherwise.

## Keep plugins up to date

Plugins update separately from Marmot. By default Marmot applies plugin security fixes by itself (`plugins.updates.auto_update: security`) and shows other updates on **Settings → Plugins**. Use `patch` to take patch releases too, or `off` to change versions only manually. See [plugin updates](../Configure/plugin-updates.md).

## Decide on telemetry

Marmot sends an anonymous usage report once a day. [Telemetry](../Configure/telemetry.md) lists what's sent and what's never sent. To turn it off:

```bash
MARMOT_TELEMETRY_ENABLED=false
```

## Check that it worked

Check that the server is ready from outside your network:

```bash
curl https://marmot.example.com/readyz
```

It answers `{"ready":true}`. Then sign in with single sign-on and confirm Marmot's startup log has no warning about the encryption key or the JWT signing key.

## Troubleshooting

| What you see | What to do |
| --- | --- |
| Startup log shows `ENCRYPTION KEY NOT SET` and pipelines can't be created | Set `MARMOT_SERVER_ENCRYPTION_KEY` and restart |
| Marmot won't start and says the encryption key file is missing, empty or doesn't hold a key | Put the file back from your backup. See [Encryption key file](../Configure/index.md#encryption-key-file) |
| Marmot won't start and logs an error about the JWT signing key | The encryption key changed. Put the previous key back, or follow [Lost encryption key](../Configure/index.md#lost-encryption-key) |
| `/readyz` keeps answering `503` | Plugins are still downloading. Check the server can reach the plugin registry, or set `plugins.registry` to your mirror |
| Sign-in redirects to the wrong address | Set `server.root_url` to the address people use |

## Next steps

- [Configuration reference](../Configure/index.md): every setting and its environment variable.
- [Single sign-on](../Configure/Authentication/index.md): connect your identity provider.
- [Manage Marmot as code](../Populating/as-code.md): keep teams, pipelines and access in a repository.
