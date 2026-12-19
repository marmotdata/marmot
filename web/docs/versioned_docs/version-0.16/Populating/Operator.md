---
sidebar_position: 7
title: Kubernetes operator
---

import { TipBox } from '@site/src/components/Steps';

# Kubernetes operator

The Marmot operator runs pipelines as Kubernetes resources instead of from the CLI or the UI. Each pipeline discovers assets from a data source and syncs them into Marmot, while the cluster handles scheduling, retries and lifecycle for you. Pipeline config lives alongside your other manifests, so changes go through the same review and GitOps workflow as everything else.

The operator watches `Run` resources and reconciles them into Kubernetes Jobs or CronJobs. Each ingestion job runs as its own pod, so you can scope credentials per data source rather than giving a single Marmot instance access to all your assets. Separate pods also keep large or frequent ingestion runs from competing with each other.

The operator is deployed with Marmot by the Helm chart, so [install Marmot with Helm](/docs/Deploy/Helm) first.

## Enabling the operator

Enable the operator in your Helm values:

```yaml
operator:
  enabled: true
```

```bash
helm upgrade marmot marmotdata/marmot -f values.yaml
```

## Permissions

The chart grants the operator only what it uses. It reads and updates `Run` resources, and creates, updates and deletes the Jobs, CronJobs, Deployments and ConfigMaps it owns. It gets no access to Secrets. Leader election uses one Lease, and the Events it records, in the release namespace.

Set `operator.watchNamespace` to reconcile Runs in a single namespace. The operator's access is then a Role and RoleBinding in that namespace only, so create the namespace before you install. Set `config.operator.namespace` to the same namespace so Marmot accepts the operator's syncs from it, and create the `marmot-ingest` ServiceAccount there for the ingestion pods, since the chart only creates it in the release namespace.

```yaml
operator:
  enabled: true
  watchNamespace: pipelines
```

Left empty, the operator watches every namespace through a ClusterRole, which lets it create workloads in any namespace. Anyone who can run a pod as the operator's ServiceAccount gets the same reach, so in that mode only cluster administrators should create pods in the release namespace.

## Creating a Run

A `Run` resource defines an ingestion pipeline. The `spec.runs` array uses the same format as the [CLI configuration file](/docs/Populating/CLI#configuration-file).

```yaml
apiVersion: runs.marmotdata.io/v1alpha1
kind: Run
metadata:
  name: my-pipeline
spec:
  schedule: "0 */6 * * *"
  runs:
    - postgresql:
        host: "db.example.com"
        port: 5432
        database: "production"
        user: "readonly"
```

The resource's `metadata.name` is used as the pipeline name for tracking ingestion state. If a pipeline with that name already exists in Marmot and was not created by the operator, the operator leaves it untouched and logs a warning; rename the Run, or delete the existing pipeline if the operator should own it.

```bash
kubectl apply -f my-pipeline.yaml
```

## Credentials

Keep credentials in a Kubernetes Secret rather than in the Run. Map each key into the ingestion container with `env`, then refer to it in `runs` as `${NAME}`. The Job pod reads the Secret directly, so the value never appears in the Run, the rendered pipeline config or Marmot's database, and the operator itself needs no access to Secrets.

```yaml
spec:
  env:
    - name: PG_PASSWORD
      valueFrom:
        secretKeyRef:
          name: postgres-readonly
          key: password
  runs:
    - postgresql:
        host: "db.example.com"
        user: "readonly"
        password: "${PG_PASSWORD}"
```

Variables starting with `MARMOT_` are reserved for the operator and are rejected. Marmot stores operator-managed pipelines with their sensitive fields masked, because the server never runs them.

Ingestion pods authenticate to Marmot with their ServiceAccount token. That identity can only start and complete runs and write assets, lineage and documentation, so a token taken from an ingestion pod cannot administer Marmot.

## Files from Secrets

Some sources need files rather than values, such as a client certificate, key and CA. List them under `volumes` and each Secret is mounted read-only into the ingestion container. This example connects to ClickHouse over HTTPS with the client certificate in the Secret `marmot-clickhouse`:

```yaml
spec:
  volumes:
    - name: clickhouse-tls
      secretName: marmot-clickhouse
      mountPath: /var/run/secrets/clickhouse
      items:
        - key: ca.crt
          path: ca.crt
        - key: tls.crt
          path: client.crt
        - key: tls.key
          path: client.key
  runs:
    - clickhouse:
        host: "clickhouse.example.com"
        protocol: http
        port: 8443
        secure: true
        user: "marmot_reader"
        ca_file: /var/run/secrets/clickhouse/ca.crt
        cert_file: /var/run/secrets/clickhouse/client.crt
        key_file: /var/run/secrets/clickhouse/client.key
```

Leave out `items` to mount every key of the Secret as a file named after it. A Run takes up to 16 volumes, Secrets and [PersistentVolumeClaims](#files-from-persistentvolumeclaims) together. No other volume type is accepted, `hostPath` included.

The files are owned by root with group 10001 and mode `0440`, and the pod runs with `fsGroup: 10001` whenever it mounts a volume. The kubelet adds the `fsGroup` to every container's groups, so the files are readable whatever user the container runs as, and by nobody else.

The Run is rejected when any of these is true:

- a `name` isn't a lowercase DNS label, or two volumes share one
- a volume names both `secretName` and `persistentVolumeClaim`, or neither, as a volume of any other type does
- a `mountPath` isn't absolute, is `/`, contains `.` or `..`, or two volumes share one
- a `mountPath` is, contains or sits inside `/config`, `/var/run/secrets/marmot` or `/var/run/secrets/kubernetes.io`
- an item's `path` is absolute or contains `.` or `..`

If a Run gets past that validation, for example with an older CRD installed, the operator builds no pod for it. It sets the Run's `Ready` condition to `False` with reason `InvalidVolumes` and a message naming the problem.

The operator still needs no access to Secrets, because the kubelet mounts them into the pod. A pod can only mount Secrets from its own namespace, so a Run can use any Secret in the namespace it is created in. Whoever can create Runs in a namespace can therefore read that namespace's Secrets through a pipeline, so grant that permission accordingly.

## Files from PersistentVolumeClaims

A file too large for a Secret, such as a database file a plugin reads, can come from a PersistentVolumeClaim in the Run's namespace. List it under `volumes` with `persistentVolumeClaim`:

```yaml
spec:
  volumes:
    - name: lakehouse
      persistentVolumeClaim:
        claimName: kelp-lakehouse
      mountPath: /data
```

| Field | Default | Description |
| --- | --- | --- |
| `persistentVolumeClaim.claimName` | required | The claim to mount, in the Run's namespace |
| `persistentVolumeClaim.readOnly` | `true` | Mount the claim read-only. Set `false` only for a plugin that changes files there |

The claim is mounted into the Job, CronJob and serving Deployment pods. The pod runs with `fsGroup: 10001` and `fsGroupChangePolicy: OnRootMismatch`, so the kubelet changes the claim's ownership only when its root directory doesn't already match. A claim that is `ReadWriteOnce` can be mounted by one node at a time, so a scheduled Run whose Jobs overlap needs `concurrencyPolicy: Forbid`, the default.

A claim's `mountPath` follows the rules in [Files from Secrets](#files-from-secrets), and it must be `/data`, `/mnt` or a path under one of them, such as `/mnt/lakehouse`. A claim mounted anywhere else, such as `/usr/lib` or `/etc/ssl`, is refused, because a writable claim there could replace the image's programs, libraries or settings. As with Secrets, the operator needs no access to claims, and whoever can create Runs in a namespace can read that namespace's claims through a pipeline.

A community plugin reaches a file on a claim only when the pipeline allows its path; see [Community plugins](#community-plugins). Mounting the claim allows nothing by itself.

## Community plugins

A Run can name a community plugin as `namespace/name` the way the CLI does, once an administrator has approved it on the Marmot server. `marmot ingest` in the pod installs exactly the approved version and runs it in the plugin sandbox, which needs the sandbox to pass its self-test on the node. The pod keeps the operator's [pod security](#pod-security) defaults and mounts no Kubernetes API token. The only token it mounts is the Marmot one the CLI signs in with, and the sandbox keeps that token from the plugin.

A plugin reaches a private endpoint, a Unix socket or a local file only when the pipeline's owner allowed it. Allowances saved on the Marmot server apply to the Run, and `allow` adds to them:

```yaml
spec:
  allow:
    hosts: ["db.internal:5432"]
    unixSockets: ["/var/run/postgresql/.s.PGSQL.5432"]
    paths: ["/etc/warehouse/ca.pem"]
  runs:
    - kelp-data/warehouse:
        host: db.internal
```

Hosts are `host:port`, and sockets and paths are absolute. The Run is rejected when a socket or path contains `.` or `..` or overlaps `/config`, `/var/run/secrets` or `/run/secrets`; a Secret a plugin reads is mounted from [`volumes`](#files-from-secrets) somewhere else. If such a Run gets past validation, the operator builds no pod and sets `Ready` to `False` with reason `InvalidAllow`.

A path on a mounted [Secret](#files-from-secrets) or [claim](#files-from-persistentvolumeclaims) is reachable only when `allow` or the pipeline's saved allowances name it. The plugin reads it, or also changes it, as its permissions declare. A plugin that changes a path on a read-only mount is refused before it starts with `the path setting names /data/kelp.duckdb, which the plugin's permissions let it change, but it is on a read-only filesystem`. Set `readOnly: false` on the claim, or point the setting at a path the plugin can write to. Secrets are always read-only.

When the sandbox fails its self-test on the node, `marmot ingest` exits with code 12 and the Job fails at once instead of retrying. The Run's `SandboxReady` condition is then `False` with reason `SandboxSelfTestFailed`, and the pod's log says what the node is missing. A Run that serves queries runs as a Deployment, whose pod restarts instead of failing; the operator reads the pod's exit code, so `SandboxReady` is `False` there too while the pod keeps exiting with code 12, and `True` once a pod is running and ready.

The operator creates no NetworkPolicy for Run pods. A NetworkPolicy of your own can limit where they connect, but whether the cluster enforces it depends on its network plugin. The sandbox and Marmot's check of each connection inside the pod apply either way. [Run community plugins in Kubernetes](../Configure/install-community-plugins.md#run-community-plugins-in-kubernetes) walks through a local kind cluster, including reaching a service on your own machine and reading a DuckDB file from a claim.

## Scheduling

Set `nodeSelector`, `tolerations` and `affinity` to choose the nodes ingestion pods run on, for example when the image is built for one architecture only. They take the same form as on a Kubernetes pod and apply to Jobs, CronJobs and serving Deployments.

```yaml
spec:
  nodeSelector:
    kubernetes.io/arch: arm64
  tolerations:
    - key: arch
      operator: Equal
      value: arm64
      effect: NoSchedule
  affinity:
    nodeAffinity:
      preferredDuringSchedulingIgnoredDuringExecution:
        - weight: 1
          preference:
            matchExpressions:
              - key: node-pool
                operator: In
                values: ["ingestion"]
```

## Pod security

Ingestion pods meet the `restricted` Pod Security Standard with no configuration, so they run in namespaces that enforce it. The operator sets these defaults on every pod:

- **Pod:** `runAsNonRoot: true`, `runAsUser: 10001`, `runAsGroup: 10001` and a `RuntimeDefault` seccomp profile, plus `fsGroup: 10001` when the pod mounts a volume and `fsGroupChangePolicy: OnRootMismatch` when it mounts a claim.
- **Every container:** `allowPrivilegeEscalation: false` and `capabilities.drop: [ALL]`.

10001 is the `marmot` user of the Marmot image. The image names its user rather than giving a number, so the pod states the number for the kubelet to check it isn't root.

The root filesystem stays writable, because ingestion downloads its plugins into the user's home directory and plugins write temporary files. With `readOnlyRootFilesystem: true` a pipeline can't download its plugins and fails to start.

To change a default, set `podSecurityContext` or `securityContext` on the Run. Each field you set replaces that field's default and the others keep theirs. A nested field such as `capabilities` or `seccompProfile` is replaced whole, so include `drop: [ALL]` if you set `capabilities`. This example runs the distroless image, whose user is 65532:

```yaml
spec:
  podSecurityContext:
    runAsUser: 65532
    runAsGroup: 65532
```

<TipBox variant="warning" title="Overrides can weaken the pod">
The operator applies your overrides as written, including ones that break the `restricted` standard, such as `runAsNonRoot: false`. Enforce Pod Security on the namespace so the API server refuses such pods.
</TipBox>

## Pod labels and annotations

Use `podLabels` and `podAnnotations` to integrate ingestion pods with service meshes, observability tools or policy engines.

On AWS, this is particularly useful for providing credentials to plugins via [IAM Roles for Service Accounts (IRSA)](https://docs.aws.amazon.com/eks/latest/userguide/iam-roles-for-service-accounts.html). Instead of storing AWS credentials in your pipeline config, annotate the pod so it automatically receives IAM permissions:

```yaml
spec:
  podAnnotations:
    eks.amazonaws.com/role-arn: "arn:aws:iam::123456789012:role/marmot-s3-reader"
  podLabels:
    team: data-engineering
  runs:
    - s3:
        bucket: "my-data-lake"
        region: "eu-west-1"
```

## Manual triggers

Trigger a scheduled pipeline outside its cron window by annotating the Run:

```bash
kubectl annotate run my-pipeline runs.marmotdata.io/trigger=true
```

This creates a temporary Job that runs immediately and cleans up after 60 seconds.

## Teardown on delete

By default, deleting a Run resource runs `marmot ingest --destroy` to remove all assets that pipeline previously discovered from Marmot. Set `teardownOnDelete: false` if you want to keep existing assets after removing the Run.

## Reference

### Run spec

| Field                        | Type                                                                                                                      | Default  | Description                                                     |
| ---------------------------- | ------------------------------------------------------------------------------------------------------------------------- | -------- | --------------------------------------------------------------- |
| `runs`                       | array                                                                                                                     | required | Source configurations, same format as CLI YAML                  |
| `serve`                      | boolean                                                                                                                   | `false`  | Run as a Deployment that ingests on start, then serves queries for the run marked `queryable: true`. See [Serve queries from your network](serve-queries.md). Cannot be combined with `schedule` |
| `schedule`                   | string                                                                                                                    |          | Cron expression. When set, creates a CronJob instead of a Job   |
| `suspend`                    | boolean                                                                                                                   | `false`  | Pause scheduled executions. Only applies when `schedule` is set |
| `concurrencyPolicy`          | `Allow` / `Forbid` / `Replace`                                                                                            | `Forbid` | How to handle concurrent Job executions                         |
| `backoffLimit`               | int                                                                                                                       | `3`      | Retries before marking a Job as failed                          |
| `activeDeadlineSeconds`      | int                                                                                                                       |          | Maximum duration (seconds) a Job may run                        |
| `successfulJobsHistoryLimit` | int                                                                                                                       | `3`      | Successful CronJob runs to retain                               |
| `failedJobsHistoryLimit`     | int                                                                                                                       | `1`      | Failed CronJob runs to retain                                   |
| `resources`                  | [ResourceRequirements](https://kubernetes.io/docs/reference/generated/kubernetes-api/v1.28/#resourcerequirements-v1-core) |          | CPU/memory requests and limits for the ingestion container      |
| `env`                        | [EnvVar](https://kubernetes.io/docs/reference/generated/kubernetes-api/v1.28/#envvar-v1-core) array                       |          | Environment variables for the ingestion container, referenced in `runs` as `${NAME}`. `MARMOT_` names are reserved |
| `volumes`                    | array                                                                                                                     |          | Volumes mounted into the ingestion container: `name`, `mountPath` and either `secretName` with optional `items` (`key`, `path`), always read-only, or `persistentVolumeClaim` (`claimName`, `readOnly`, default `true`). See [Files from Secrets](#files-from-secrets) and [Files from PersistentVolumeClaims](#files-from-persistentvolumeclaims) |
| `nodeSelector`               | map                                                                                                                       |          | Node labels the ingestion pod must match                        |
| `tolerations`                | [Toleration](https://kubernetes.io/docs/reference/generated/kubernetes-api/v1.28/#toleration-v1-core) array               |          | Taints the ingestion pod tolerates                              |
| `affinity`                   | [Affinity](https://kubernetes.io/docs/reference/generated/kubernetes-api/v1.28/#affinity-v1-core)                         |          | Node affinity, pod affinity and pod anti-affinity for the ingestion pod |
| `podSecurityContext`         | [PodSecurityContext](https://kubernetes.io/docs/reference/generated/kubernetes-api/v1.28/#podsecuritycontext-v1-core)     | see [Pod security](#pod-security) | Merged over the pod defaults, field by field |
| `securityContext`            | [SecurityContext](https://kubernetes.io/docs/reference/generated/kubernetes-api/v1.28/#securitycontext-v1-core)           | see [Pod security](#pod-security) | Merged over the defaults of every container, field by field |
| `podLabels`                  | map                                                                                                                       |          | Additional labels applied to the pod template                   |
| `podAnnotations`             | map                                                                                                                       |          | Additional annotations applied to the pod template              |
| `allow`                      | object                                                                                                                    |          | What community plugins may reach beyond their settings: `hosts`, `unixSockets` and `paths`. See [Community plugins](#community-plugins) |
| `teardownOnDelete`           | boolean                                                                                                                   | `true`   | Run `marmot ingest --destroy` when the Run is deleted           |

### Operator Helm values

| Key                       | Default                | Description                               |
| ------------------------- | ---------------------- | ----------------------------------------- |
| `operator.enabled`        | `false`                | Enable the operator Deployment and CRD    |
| `operator.replicas`       | `1`                    | Number of operator replicas               |
| `operator.leaderElect`    | `true`                 | Enable leader election for HA             |
| `operator.watchNamespace` | `""` (all)             | Reconcile Runs in this namespace only, with a Role there instead of a ClusterRole; see [Permissions](#permissions) |
| `operator.marmot.url`     | auto-detected          | Marmot API URL passed to Job pods         |
| `operator.resources`      | 100m/128Mi, 500m/256Mi | Operator pod resource requests and limits |

## Next steps

- [Plugins](../Plugins/index.md): every plugin and its configuration.
- [Run plugins from the CLI](CLI.md): the pipeline config format `Run` resources use.
