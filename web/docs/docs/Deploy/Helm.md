---
sidebar_position: 3
title: Helm and Kubernetes
description: Deploy Marmot to Kubernetes with the official Helm chart.
---

# Helm and Kubernetes

Deploy Marmot to a Kubernetes cluster with the official Helm chart.

import { Steps, Step, Tabs, TabPanel, TipBox } from '@site/src/components/Steps';

## Install

<Steps>
  <Step title="Add the Helm repository">

```bash
helm repo add marmotdata https://marmotdata.github.io/charts
helm repo update
```

  </Step>
  <Step title="Install Marmot">

```bash
helm install marmot marmotdata/marmot
```

  </Step>
  <Step title="Sign in">

Forward the port to your machine:

```bash
kubectl port-forward svc/marmot 8080:8080
```

Then open [http://localhost:8080](http://localhost:8080) and choose your password. You sign in as `admin`.

For the first 30 minutes, whoever opens a new Marmot first can choose that password. After that you need a link, which this prints:

```bash
kubectl exec deploy/marmot -- marmot setup-link --config /etc/marmot/config.yaml
```

After the install, `helm status marmot` shows both commands with the names of your own release. After an upgrade it shows only the first.

  </Step>
</Steps>

### Choose the password beforehand

If you install with an ingress or a load balancer, or from Terraform or a GitOps repository, set the password before Marmot starts. Name a Secret that holds the password for `admin`:

```yaml
config:
  auth:
    adminPasswordSecretRef:
      name: marmot-admin
      key: password
```

Nobody can then choose it in the browser. Once `admin` has a password, changing the Secret doesn't change it.

## Database

Marmot needs PostgreSQL. Use one of these:

<Tabs items={[
{ label: "Your own PostgreSQL", value: "external" },
{ label: "Embedded PostgreSQL", value: "embedded" },
{ label: "CloudNativePG", value: "cnpg" }
]}>
<TabPanel>

Connect Marmot to your existing PostgreSQL database:

```yaml
config:
  database:
    host: postgres.example.com
    port: 5432
    user: marmot
    passwordSecretRef:
      name: marmot-db-secret
      key: password
    name: marmot
    sslmode: require
```

  </TabPanel>
  <TabPanel>

For development and testing, turn on the embedded PostgreSQL:

```bash
helm install marmot marmotdata/marmot \
  --set postgresql.enabled=true
```

The chart generates a PostgreSQL password Secret named `<release>-postgresql`
with a `password` key and reuses it on upgrades. To use an existing Secret:

```yaml
postgresql:
  auth:
    existingSecret: marmot-postgres-credentials
    passwordKey: password
```

The embedded PostgreSQL stays on one major version (17) and one Debian release (bookworm). Chart updates move it to newer patch releases only. A data directory works only with the major version that created it, so setting `postgresql.image` to another major on an existing volume leaves the pod failing to start. To change major version, dump the database with `pg_dump` from the running pod, reinstall with a new volume and restore it with `psql`, or move to your own PostgreSQL or CloudNativePG.

  </TabPanel>
  <TabPanel>

For production, [CloudNativePG](https://cloudnative-pg.io/) runs PostgreSQL with automatic failover, read replicas and connection pooling.

<Steps>
  <Step title="Install the CloudNativePG operator">

Install the operator with the [CloudNativePG installation guide](https://cloudnative-pg.io/documentation/current/installation_upgrade/), or apply its release manifest:

```bash
kubectl apply --server-side -f \
  https://raw.githubusercontent.com/cloudnative-pg/cloudnative-pg/main/releases/cnpg-1.31.0.yaml
```

  </Step>
  <Step title="Configure and install Marmot with CNPG">

```yaml
# values.yaml
cnpg:
  enabled: true
  instances: 3  # 1 primary + 2 read replicas
  password: "<database-password>"

  parameters:
    shared_buffers: "256MB"
    work_mem: "64MB"
    effective_cache_size: "1GB"

  persistence:
    size: "10Gi"

  pooler:
    enabled: true
    instances: 2
    poolMode: "transaction"
```

```bash
helm install marmot marmotdata/marmot -f values.yaml
```

  </Step>
  <Step title="Verify the cluster is ready">

```bash
kubectl get clusters
kubectl get pods -l cnpg.io/cluster=marmot-cnpg
```

Every pod shows `Running`, and the primary's name ends in `-1`.

  </Step>
</Steps>

The chart's default PostgreSQL image is `ghcr.io/cloudnative-pg/postgresql:16.16-standard-bookworm`, pinned by digest. Earlier chart versions used `postgresql:16`, a tag on Debian bullseye that no longer gets patch releases. If you did not set `cnpg.image`, upgrading the chart rolls the cluster onto the new image: the same PostgreSQL major version on Debian bookworm, which ships a newer C library. Indexes that sort text with a C library collation can then be in the wrong order. The chart creates the cluster with the `C` collation, which the change does not affect, so check first:

```bash
kubectl exec marmot-cnpg-1 -- psql -d marmot -c \
  "SELECT datname, datcollate, datcollversion FROM pg_database"
```

If a database uses a collation other than `C` or `POSIX`, rebuild its indexes and record the new collation version, once per database:

```sql
REINDEX DATABASE marmot;
ALTER DATABASE marmot REFRESH COLLATION VERSION;
```

To move to another PostgreSQL major version, set `cnpg.image` to an image of that major on an operator version that supports in-place major upgrades; see [PostgreSQL upgrades](https://cloudnative-pg.io/documentation/current/postgres_upgrades/) in the CloudNativePG documentation.

  </TabPanel>
</Tabs>

## Encryption key

Marmot encrypts the credentials it stores with this key, so every install needs one.

<Tabs items={[
{ label: "Generated by the chart", value: "auto" },
{ label: "Your own key", value: "custom" },
{ label: "None (development only)", value: "disable" }
]}>
<TabPanel>

By default the chart generates a key and stores it in a Secret:

```yaml
config:
  server:
    autoGenerateEncryptionKey: true
```

<TipBox variant="warning" title="Back up the generated key">
If the Secret is deleted, Marmot can't read the credentials it stored. Back the key up as soon as you install.
</TipBox>

A pre-install and pre-upgrade hook generates the key with a short shell script that calls the Kubernetes API through curl, using the official `curlimages/curl` image. It runs under its own ServiceAccount, which may create Secrets and read only the key's Secret, and is removed once the hook succeeds. When the Secret already exists the hook leaves it alone, so `helm upgrade` and every later run of the hook keep the same key. Its image is pinned by digest; set `encryptionKeyJob.image` to use a mirror.

The hook has been tested with `helm install`, `helm upgrade` and `helm template | kubectl apply`. Argo CD renders the chart the same way and runs the hook as a PreSync hook; the Secret carries `argocd.argoproj.io/sync-options: Prune=false` and `argocd.argoproj.io/compare-options: IgnoreExtraneous` so Argo CD neither prunes it nor reports it as out of sync, but the hook has not been tested in a running Argo CD.

If you apply rendered manifests yourself, the finished Job is deleted after five minutes (`ttlSecondsAfterFinished: 300`). Wait for that, or delete the Job, before applying a newer chart version, because a Job's pod template cannot be changed.

For a release named `marmot`, the Secret is `marmot-encryption-key`:

```bash
kubectl get secret marmot-encryption-key \
  -o jsonpath='{.data.encryption-key}' | base64 -d
```

  </TabPanel>
  <TabPanel>

<Steps>
  <Step title="Generate an encryption key">

```bash
marmot generate-encryption-key
# or
openssl rand -base64 32
```

  </Step>
  <Step title="Create a Kubernetes secret">

```bash
kubectl create secret generic marmot-encryption \
  --from-literal=encryption-key="<encryption-key>"
```

  </Step>
  <Step title="Configure the Helm chart">

```yaml
config:
  server:
    autoGenerateEncryptionKey: false
    encryptionKeySecretRef:
      name: marmot-encryption
      key: encryption-key
```

  </Step>
</Steps>

  </TabPanel>
  <TabPanel>

For local development only, Marmot can run without a key and store credentials unencrypted:

```yaml
config:
  server:
    autoGenerateEncryptionKey: false
    allow_unencrypted: true
```

<TipBox variant="danger" title="Development only">
Every stored credential would be readable by anyone with access to the database. Never use this in production.
</TipBox>

  </TabPanel>
</Tabs>

## Plugins

Marmot downloads a plugin the first time something needs it: saving or testing a pipeline, a scheduled run, or **Install** on **Settings → Plugins**. Every pod downloads the installed plugins again when it starts, and takes traffic only once they are ready.

To download plugins at startup before anyone asks for them, list them by id, or use `all` for every plugin the release pins:

```yaml
plugins:
  preinstall: [postgresql, kafka]
```

The chart passes the list to Marmot as `MARMOT_PLUGINS_PREINSTALL`.

### Plugin storage

Plugins live in `/var/lib/marmot/plugins`. Each pod's limit of 6 GiB of ephemeral storage fits every plugin, about 5 GB. The request stays at 1 GiB, so the pod still fits on a small node.

A persistent volume keeps the plugins across restarts, so a new pod doesn't download them again. It's off by default, so an upgrade never creates a volume. For a single replica without autoscaling, turn it on with the default 6 GiB `ReadWriteOnce` volume:

```yaml
plugins:
  persistence:
    enabled: true
```

An update then stops the old pod before it starts the new one, because only one of them can use the volume. A `strategy` set in values takes precedence.

With autoscaling or more than one replica, every pod mounts the same volume, so it needs a storage class that supports `ReadWriteMany`, such as one backed by NFS or Amazon EFS:

```yaml
plugins:
  persistence:
    enabled: true
    storageClass: <rwx-storage-class>
    accessModes: [ReadWriteMany]
```

The chart refuses to render a `ReadWriteOnce` volume for more than one pod. To mount a claim you created yourself, set `plugins.persistence.enabled: true` and `plugins.persistence.existingClaim`, and set `accessModes` to match the claim.

The pod runs as user and group `65534`, and `podSecurityContext.fsGroup` gives that group write access to the volume. Keep `fsGroup` and `securityContext.runAsGroup` the same if you change either, because Marmot refuses plugin files that another group can write.

## Plugin tools

[Plugin tools](../plugin-tools.md) work without any setting. [Run plugin tools on your server](../Configure/plugin-tools.md) explains the runner behind them. In the chart:

- **Storage.** Turn on [plugin storage](#plugin-storage) before you rely on the policy file or the audit log. Both live on that volume.
- **Connection pooler.** The chart handles its own CloudNativePG pooler. With a pooler of your own, set `config.database.direct_host` to the database itself.
- **Several replicas.** The chart gives each pod its own address. If you use network policies, let Marmot's pods reach each other on port 8443.
- **Kubernetes tools.** Marmot's service account has no access for them until you grant it. See [Use the runner that comes with Marmot](../Populating/kubernetes-tools.md#use-the-runner-that-comes-with-marmot).

To run tools only on runners of your own:

```yaml
config:
  plugins:
    local_runner:
      enabled: false
```

## Serving plugins

To let plugins that run in your own networks answer data queries, turn on the serve listener. It needs an encryption key.

```yaml
config:
  query:
    serve:
      enabled: true
serveService:
  type: LoadBalancer
```

The chart opens port 8443, creates a separate `<release>-serve` Service for it and tells each replica the address its peers forward queries to. Expose the Service with a TCP load balancer or TLS passthrough, never one that terminates TLS. See [Serve queries from your network](../Populating/serve-queries.md#networking).

## Upgrades

Each chart version installs one Marmot release unless you set `image.tag`, so upgrading the chart upgrades Marmot too. Chart 1.8.0 installs Marmot 0.11.0; later charts install a newer release.

Before you upgrade from Marmot 0.12 or earlier, back up the database. Those releases don't start on an upgraded database, so `helm rollback` works only after you restore the backup. See [Upgrade to 0.13](upgrade-0.13.md) for what changes in the catalog. To stay on the release you have, set `image.tag` to it.

Marmot 0.16.3 downloads about 2 GB of plugins into each new pod before the pod takes traffic. That can take longer than the five minutes `helm upgrade --wait` allows, so add `--timeout 20m` when you use `--wait` or `--atomic`.

The chart upgrades replicas one at a time, the Kubernetes default. Upgrading to the first release that encrypts the [session signing key](../Configure/index.md#session-signing-key) is the exception: replicas of the earlier and the new release reject each other's sessions. For that upgrade, stop every old replica at once, then remove the setting:

```yaml
strategy:
  type: RollingUpdate
  rollingUpdate:
    maxSurge: 0
    maxUnavailable: 100%
```

Don't use `type: Recreate` for this: Helm 4 can't switch an existing install to it.

## Chart values

Every value the chart takes, with its default:

```bash
helm show values marmotdata/marmot
```

Or read [`values.yaml` on GitHub](https://github.com/marmotdata/marmot/blob/main/charts/marmot/values.yaml).

## Next steps

- [Configuration reference](../Configure/index.md): every setting, set under `config` in the chart's values.
- [Plugin updates](../Configure/plugin-updates.md): how installed plugins get new versions.
- [Monitoring and metrics](../metrics.md): scrape Marmot with the Prometheus Operator.
- [Single sign-on](../Configure/Authentication/index.md): let your team sign in with your identity provider.
