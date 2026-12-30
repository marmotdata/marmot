<div align="center">
  <img src="https://marmotdata.github.io/charts/marmot.svg" width="120">

# Marmot Helm Chart

Deploy Marmot to your Kubernetes cluster using the official Helm chart.

[Documentation](https://marmotdata.io/docs/Deploy/Helm) | [GitHub](https://github.com/marmotdata/marmot)

</div>

## What is Marmot?

Marmot is an open-source data catalog that helps teams discover, understand, and govern their data assets. It's designed for modern data ecosystems where data flows through multiple systems, formats, and teams.

## Quick Start

### Add the Helm repository

```bash
helm repo add marmotdata https://marmotdata.github.io/charts
helm repo update
```

### Install Marmot

```bash
helm install marmot marmotdata/marmot
```

### Access the UI

Port-forward to access the dashboard:

```bash
kubectl port-forward svc/marmot 8080:8080
```

Open [http://localhost:8080](http://localhost:8080) and choose the password of the user `admin`. For the first 30 minutes whoever opens a new Marmot first can do so. After that, this prints a link to choose it:

```bash
kubectl exec deploy/marmot -- marmot setup-link --config /etc/marmot/config.yaml
```

If others can reach Marmot, set the password beforehand: name a Secret that holds it in `config.auth.adminPasswordSecretRef`.

> Marmot 0.16 and earlier have no such link: open [http://localhost:8080](http://localhost:8080) and sign in as `admin` with the password `admin`, then change it.

## Database Configuration

Marmot requires PostgreSQL. Choose one of the following options:

### External PostgreSQL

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

### Embedded PostgreSQL

For development and testing, enable the embedded PostgreSQL:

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

### CloudNativePG

For production Kubernetes deployments, [CloudNativePG](https://cloudnative-pg.io/) provides a robust PostgreSQL operator with automatic failover, read replicas and connection pooling.

1. Install the CloudNativePG operator:

```bash
kubectl apply --server-side -f \
  https://raw.githubusercontent.com/cloudnative-pg/cloudnative-pg/main/releases/cnpg-1.31.0.yaml
```

2. Configure and install Marmot with CNPG:

```yaml
# values.yaml
cnpg:
  enabled: true
  instances: 3
  password: "your-secure-password"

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

3. Verify the cluster is ready:

```bash
kubectl get clusters
kubectl get pods -l cnpg.io/cluster=marmot-cnpg
```

All pods should show `Running` status with the primary indicated by the `-1` suffix.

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

## Encryption Key

Marmot encrypts sensitive pipeline credentials. You must configure an encryption key.

### Auto-Generated (Default)

The Helm chart can auto-generate an encryption key for you (enabled by default):

```yaml
config:
  server:
    autoGenerateEncryptionKey: true
```

A pre-install and pre-upgrade hook generates the key with a short shell script that calls the Kubernetes API through curl, using the official `curlimages/curl` image. It runs under its own ServiceAccount that may create Secrets and read only the key's Secret, and leaves the Secret alone when it already exists, so `helm upgrade` and every later run of the hook keep the same key. The Secret is annotated so Argo CD neither prunes it nor reports it as out of sync, though the hook has been tested only with Helm and `helm template | kubectl apply`, not in a running Argo CD. Applied without Helm, the finished Job is deleted after five minutes; delete it sooner before applying a newer chart version, since a Job's pod template cannot change. Its image is pinned by digest; set `encryptionKeyJob.image` to use a mirror.

> **Back Up Your Key**: If the generated secret is deleted, you'll lose access to encrypted credentials. Back it up immediately after installation.

Retrieve the auto-generated key:

```bash
kubectl get secret <release-name>-marmot-encryption-key \
  -o jsonpath='{.data.encryption-key}' | base64 -d
```

### Bring Your Own

1. Generate an encryption key:

```bash
marmot generate-encryption-key
# or
openssl rand -base64 32
```

2. Create a Kubernetes secret:

```bash
kubectl create secret generic marmot-encryption \
  --from-literal=encryption-key="your-generated-key"
```

3. Configure the Helm chart:

```yaml
config:
  server:
    autoGenerateEncryptionKey: false
    encryptionKeySecretRef:
      name: marmot-encryption
      key: encryption-key
```

## Plugins

Marmot 0.16 and earlier download every core plugin when a pod starts, about 2 GB, and the pod takes no traffic until they are there. `plugins.preinstall` has no effect on them.

Later releases download a plugin the first time a pipeline, a run or an install needs it, and each pod downloads the installed set again when it starts. Set `plugins.preinstall` to a list of plugin ids, or `[all]`, to download them at startup instead.

`plugins.persistence` keeps the plugins on a volume across restarts. It's off by default, so an upgrade never creates a volume. With `enabled: true` and autoscaling off and `replicaCount` 1, the default `ReadWriteOnce` volume works, and an update stops the old pod before the new one starts. With autoscaling or more than one replica, use a `ReadWriteMany` storage class and `accessModes: [ReadWriteMany]`; the chart refuses to render a `ReadWriteOnce` volume for several pods:

```yaml
plugins:
  persistence:
    enabled: true
    storageClass: <rwx-storage-class>
    accessModes: [ReadWriteMany]
```

## Plugin tools

Marmot runs plugin tools in a child process, the local runner, once a pipeline has one switched on. With several replicas, one pod runs it and the others pass calls on to it. Set `config.plugins.local_runner.enabled` to `false` to run tools only on runners of your own.

- **Audit log and policy file:** they live on the plugin volume. Without `plugins.persistence` they are lost when a pod is replaced.
- **Connection pooler:** with a pooler of your own in front of PostgreSQL, set `config.database.direct_host` to the database itself. The chart sets it for the CloudNativePG pooler.
- **Kubernetes tools:** `localRunner.kubernetesTools` grants Marmot's ServiceAccount what the tools you name need, in the release's namespace only. Read the comment above it in `values.yaml` first, because access to change a workload reaches further than the tool does.

```yaml
localRunner:
  kubernetesTools: [workload_status, pod_logs]
```

## Upgrades

Each chart version installs one Marmot release unless you set `image.tag`, so upgrading the chart upgrades Marmot too. Chart 1.8.0 installs Marmot 0.11.0; later charts install a newer release.

Before you upgrade from Marmot 0.12 or earlier, back up the database. Those releases don't start on an upgraded database, so `helm rollback` works only after you restore the backup. To stay on the release you have, set `image.tag` to it.

Marmot 0.16.3 downloads about 2 GB of plugins into each new pod before the pod takes traffic. That can take longer than the five minutes `helm upgrade --wait` allows, so add `--timeout 20m` when you use `--wait` or `--atomic`.

The Deployment uses the Kubernetes default rolling update, and `strategy` sets its `spec.strategy`. Upgrading to the first release that encrypts the session signing key is the exception: replicas of the earlier and the new release reject each other's sessions, so stop every old replica at once. Set the strategy for that upgrade and remove it afterwards:

```yaml
strategy:
  type: RollingUpdate
  rollingUpdate:
    maxSurge: 0
    maxUnavailable: 100%
```

Don't use `type: Recreate` for this: Helm 4 cannot switch an existing install to it.

## Reference

For all available configuration options, view the chart's defaults:

```bash
helm show values marmotdata/marmot
```

Or browse the [values.yaml on GitHub](https://github.com/marmotdata/marmot/blob/main/charts/marmot/values.yaml).

## Links

- [Full Documentation](https://marmotdata.io/docs/introduction)
- [Helm / Kubernetes Guide](https://marmotdata.io/docs/Deploy/Helm)
- [GitHub](https://github.com/marmotdata/marmot)
- [Discord Community](https://discord.gg/TWCk7hVFN4)
