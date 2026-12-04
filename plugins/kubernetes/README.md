The Kubernetes plugin discovers namespaces, services, deployments, stateful sets, cron jobs, and pods from Kubernetes clusters. Each resource kind can be toggled on or off, and discovery can be scoped to specific namespaces or a label selector.

Discovered resources are linked together: namespaces contain their resources, services link to the deployments and stateful sets they expose (matched by selector), and workloads link to their pods (matched by owner references). Cron jobs come with run history built from their recent job runs, so the catalog shows whether the nightly pipeline actually succeeded. When `cluster_name` is set, a Cluster asset is created as the root of the tree.

Pods are not discovered by default because they are short-lived and can flood the catalog; enable `discover_pods` when pod-level visibility is worth the churn. One-off Jobs are never cataloged for the same reason; only jobs owned by a cron job are used, as run history.

Any other resource type, usually a CRD, can be catalogued too, with its health read from its status conditions, and built-in [profiles](#profiles) add what one family of CRDs means. The `flux` profile catalogues Flux's sources, Kustomizations and HelmReleases, links them to the workloads they deploy, and adds tools to reconcile, suspend and resume them.

## Prerequisites

The plugin needs read access to the resources it discovers. When running inside a cluster, bind a role like this to the service account Marmot runs as:

```yaml
apiVersion: rbac.authorization.k8s.io/v1
kind: ClusterRole
metadata:
  name: marmot-discovery
rules:
  - apiGroups: [""]
    resources: ["namespaces", "services", "pods"]
    verbs: ["get", "list"]
  - apiGroups: ["apps"]
    resources: ["deployments", "statefulsets", "replicasets"]
    verbs: ["get", "list"]
  - apiGroups: ["batch"]
    resources: ["cronjobs", "jobs"]
    verbs: ["get", "list"]
```

Custom resources need the same read access to their own types, and `list` on API discovery, which every authenticated user has by default. For the `flux` profile:

```yaml
  - apiGroups: ["source.toolkit.fluxcd.io"]
    resources: ["gitrepositories", "ocirepositories", "helmrepositories", "helmcharts", "buckets"]
    verbs: ["get", "list"]
  - apiGroups: ["kustomize.toolkit.fluxcd.io"]
    resources: ["kustomizations"]
    verbs: ["get", "list"]
  - apiGroups: ["helm.toolkit.fluxcd.io"]
    resources: ["helmreleases"]
    verbs: ["get", "list"]
```

The `resource_not_ready` trigger also needs `watch` on those types. Types the role cannot read are skipped with a warning; types the cluster does not serve, such as HelmRelease without helm-controller, are skipped quietly.

:::tip[Managed clusters]
This plugin is for self-managed and on-prem clusters. For managed clusters that authenticate with cloud IAM, use the dedicated plugins, which reuse this plugin's discovery engine:

- Amazon EKS: the [EKS plugin](./EKS)
- Google GKE: the [GKE plugin](./GKE)

:::

:::tip[Authentication]
The plugin supports four authentication methods:

- Marmot's identity: set `host` and choose "Marmot's identity". Marmot mints a short-lived token for the pipeline on every call, bound to that API server, which the API server's JWT authenticator verifies against Marmot's published keys. Nothing to create or rotate; see [Connecting with Marmot's identity](#connecting-with-marmots-identity).
- In-cluster: when Marmot runs inside Kubernetes and no connection settings are provided, the pod's service account is used automatically. The projected token is rotated automatically, so there is nothing to refresh.
- Kubeconfig: `$KUBECONFIG` or `~/.kube/config` is used when Marmot runs somewhere kubectl already works. Set `kubeconfig_path` and `context` to pick a specific file and context.
- Direct token: set `host`, `token`, and `ca_certificate` to connect to any cluster with a service account token.

:::

### Connecting with Marmot's identity

The API server must trust Marmot's workload identity issuer, which takes structured authentication (Kubernetes 1.30 or later) and an API server that can fetch the issuer's keys. Marmot shows both files below with its issuer, the audience (the API server's own address) and the pipeline's subject filled in:

```yaml
apiVersion: apiserver.config.k8s.io/v1beta1
kind: AuthenticationConfiguration
jwt:
  - issuer:
      url: https://<marmot-host>
      audiences:
        - https://<api-server-host>:6443
    claimMappings:
      username:
        claim: sub
        prefix: "marmot:"
```

Pass it to the API server with `--authentication-config`, which cannot be combined with the `--oidc-*` flags. Then bind the pipeline's user, `marmot:pipeline:<pipeline-name>`, to the read-only role above. On EKS, add Marmot as an OIDC identity provider for the cluster instead. GKE does not take another issuer: use the GKE plugin.

### Connecting with a service account token

Create a service account bound to the read-only role above and mint a token for it:

```bash
kubectl create serviceaccount marmot-discovery
kubectl create clusterrolebinding marmot-discovery \
  --clusterrole=marmot-discovery --serviceaccount=default:marmot-discovery
kubectl create token marmot-discovery --duration=48h
```

:::warning[Tokens expire]
`kubectl create token` mints a time-bounded token, and the API server caps the lifetime (often 48h) regardless of the `--duration` you request, so a scheduled ingest will start failing once it expires. For unattended discovery, prefer in-cluster auth (its token is rotated automatically), or rotate the token on a schedule. A long-lived token can be created with a [`kubernetes.io/service-account-token` Secret](https://kubernetes.io/docs/concepts/configuration/secret/#service-account-token-secrets), but that is discouraged upstream and disabled on some clusters.
:::

Then give the plugin the cluster endpoint, the token, and the cluster's CA certificate. The connection fields go in the same config as the discovery options, not a separate file:

```yaml
host: "https://mycluster.example.com:6443"
token: "${K8S_SA_TOKEN}"
ca_certificate: |
  -----BEGIN CERTIFICATE-----
  ...
  -----END CERTIFICATE-----
cluster_name: "prod"
namespaces:
  - "payments"
  - "orders"
discover_pods: false
tags:
  - "kubernetes"
  - "${labels.team}"
```

## Custom resources

List extra resource types under `resources`. Give `kind` or the plural `resource`; the version defaults to the one the API server prefers for the group, or else the first other version that serves the kind, and whether it is namespaced comes from discovery, so the config keeps working when a CRD moves to a new version.

```yaml
resources:
  - group: "cert-manager.io"
    kind: "Certificate"
  - group: "postgresql.cnpg.io"
    resource: "clusters"
    asset_type: "CNPG Cluster"
```

Each object becomes an asset of its kind, or of `asset_type`, which is required when the kind is one the plugin already catalogues, such as Knative's `Service`. Namespaced objects follow `namespaces`, `exclude_namespaces` and `label_selector` like the built-in kinds; cluster-scoped ones are named like namespaces, under the cluster.

Every custom resource carries its health in the [kstatus](https://github.com/kubernetes-sigs/cli-utils/tree/master/pkg/kstatus) style, read from fields most controllers share:

| Status | When |
| --- | --- |
| `Terminating` | The object is being deleted |
| `Failed` | `Stalled` is True, or `Ready` is False |
| `InProgress` | `status.observedGeneration` is behind `metadata.generation`, `Reconciling` is True, or `Ready` is Unknown |
| `Current` | `Ready` is True, or nothing above holds |

The reason and message of the condition that decided it, both generations and `spec.suspend` are recorded as well.

Owner references link everything catalogued: a custom resource to the Deployment or StatefulSet its operator runs, or one custom resource to another. Lineage only ever points at assets the same run catalogued, so an edge never dangles.

## Profiles

A profile is built-in knowledge of one family of CRDs: which types to catalogue, what their fields mean, how they link to the rest of the cluster, and a few typed tools. A profile's tools are on whenever the cluster serves at least one of its types, so a cluster running Flux has the Flux tools with no setting; which of them a run may call is still up to the tools policy. Name profiles to catalogue their objects and watch them with `resource_not_ready`:

```yaml
cluster_name: "prod"
profiles:
  - "flux"
```

### Flux

The `flux` profile catalogues GitRepository, OCIRepository, HelmRepository, HelmChart, Bucket, Kustomization and HelmRelease objects, at whichever version the cluster serves. Besides the custom resource fields, assets record the interval, timeout, last applied and attempted revisions, source reference and `dependsOn`; Kustomizations their path, prune, wait, target namespace and inventory size; HelmReleases their chart, version constraint, installed chart and app version and release status; sources their URL, reference and artifact revision.

Lineage links:

- each source to the Kustomizations, HelmCharts and HelmReleases that read it (`FEEDS`)
- each Kustomization or HelmRelease to those that depend on it (`DEPENDS_ON`)
- each Kustomization to every catalogued object in its `status.inventory`, and each Kustomization and HelmRelease to every catalogued object carrying its `kustomize.toolkit.fluxcd.io/*` or `helm.toolkit.fluxcd.io/*` labels (`DEPLOYS`)

The deployed objects are the plugin's own Deployment, StatefulSet, CronJob, Service, Namespace and custom resource assets, so the edges land on the same assets the rest of the catalog links to. A Kustomization applied by another Kustomization is linked to it the same way.

Use `ignore_reasons: ["DependencyNotReady"]` on `resource_not_ready` so a failing Kustomization does not also fire for every Kustomization waiting on it.

## Tools

Besides discovery, the plugin can make a small set of typed changes, which a runner allowed to take tools runs on your behalf. Every tool is previewed with a server-side dry run first, and runs only if the object is still exactly as previewed.

| Tool | Changes | Undone by |
| --- | --- | --- |
| `scale` | A Deployment's or StatefulSet's replica count | `scale` back to the previous count |
| `rollout_restart` | A Deployment's, StatefulSet's or DaemonSet's pods, with a rolling update | Nothing needed: the workload returns to the same state |
| `rollout_undo` | A Deployment's pod template, restored from an earlier revision | `rollout_undo` to the revision it replaced (the `marmot-kubernetes-tools` chart refuses it; see its README) |
| `cordon`, `uncordon` | Whether a node accepts new pods | Each other |
| `suspend_cronjob`, `resume_cronjob` | Whether a CronJob starts new runs | Each other |
| `reconcile` | Asks Flux to reconcile a source, Kustomization or HelmRelease now, by setting `reconcile.fluxcd.io/requestedAt` as `flux reconcile` does | Nothing needed: it applies what Git already holds |
| `suspend`, `resume` | Whether Flux reconciles a source, Kustomization or HelmRelease (`spec.suspend`); `resume` also requests a reconcile, as `flux resume` does | Each other |

Each change is made with the field manager `marmot` and leaves `marmot.io/origin` (the run that made it) and `marmot.io/actor` (who asked) annotations on the object. No tool reads a Secret, reaches into a pod, or creates or deletes anything.

Objects that Flux or Argo CD manage are refused, since their changes belong in Git and the next reconcile would revert them. The Flux tools are the exception: they act on Flux's own objects, which is how Flux is operated, and need the `flux` profile enabled. None of them edits anything else in a spec, so a real change to what Flux deploys still goes through Git. Suspending a Kustomization that another Kustomization applies warns that Git may set `spec.suspend` back. Limit tools further with:

```yaml
tools:
  max_replicas: 20
  namespaces:
    - "payments"
  selector: "marmot.io/tools=enabled"
  allow_gitops_managed: false
```

Without `namespaces`, tools may change every namespace except `kube-system`, `kube-public` and `kube-node-lease`. The [`marmot-kubernetes-tools` chart](https://github.com/marmotdata/marmot/tree/main/charts/marmot-kubernetes-tools) creates a service account with exactly the access the built-in tools need, and an admission policy that refuses anything else from it.

The chart does not cover the Flux tools yet. They need `get` and `patch` on the Flux types, on top of the read access above:

```yaml
  - apiGroups: ["source.toolkit.fluxcd.io"]
    resources: ["gitrepositories", "ocirepositories", "helmrepositories", "helmcharts", "buckets"]
    verbs: ["get", "patch"]
  - apiGroups: ["kustomize.toolkit.fluxcd.io"]
    resources: ["kustomizations"]
    verbs: ["get", "patch"]
  - apiGroups: ["helm.toolkit.fluxcd.io"]
    resources: ["helmreleases"]
    verbs: ["get", "patch"]
```

`patch` on these types lets a holder change any field of them, so bind it only to the runner's service account, and only in the namespaces `tools.namespaces` names.

### Reads

Five tools only read, so a task can look before it proposes a change. They need no plan and no approval, but the runner's policy must still name each one, and they keep to the same `namespaces` and `selector`. Objects Flux or Argo CD manage are readable.

| Read | Returns |
| --- | --- |
| `workload_status` | A Deployment's, StatefulSet's or DaemonSet's replica counts and conditions, and up to 20 of its pods, failing ones first, with phase, readiness, restarts, waiting reasons, last termination and how long each has been failing |
| `pod_logs` | Up to 200 of a container's last lines, or its previous instance's, with credentials redacted and each line capped at 2 KiB |
| `recent_events` | Up to 50 of a namespace's newest events, or one object's, with messages capped at 512 characters |
| `flux_status` | A Flux object's health, conditions, revisions, source, `dependsOn`, suspension and up to 20 of its newest events. Needs Flux on the cluster, and `list` on events |
| `flux_list` | Up to 100 Flux objects across the cluster, or in one `namespace`, failing ones first, with status, suspension, Ready reason and message and last revision. By default only those not Ready or suspended; `include_ready` lists them all and `kind` narrows to one kind. Needs Flux on the cluster, and `list` on the Flux types |

Logs, event and condition messages are written by whatever runs in the cluster, or quote what Git holds, so every read is marked untrusted. Redaction covers bearer tokens, `Authorization` headers, AWS access key ids and secret keys, private key blocks, `password`, `secret`, `token` and `api_key` values and anything shaped like a JWT. It is a safeguard, not a guarantee.

## Triggers

Triggers watch the cluster and report what goes wrong as small, typed events. They only read. Which triggers run, and every parameter, comes from the runner's own policy: Marmot never sends the plugin a trigger, a parameter or an expression, it only receives the events.

| Trigger | Fires when |
| --- | --- |
| `workload_unhealthy` | A workload or its pods have been `crash_looping`, `image_pull_failing`, `config_error`, `oom_killed`, `not_ready`, `unschedulable`, `replicas_unavailable`, `rollout_stuck` or `job_failed` for `for_minutes`. A pod's condition is reported against the workload that owns it |
| `node_unhealthy` | A node has been `not_ready`, under `memory_pressure`, `disk_pressure` or `pid_pressure`, `network_unavailable`, or cordoned (`unschedulable_for`) for `for_minutes` |
| `warning_events` | An object has gathered `min_count` Warning events of one listed reason within `window_minutes`. Events are best effort, so prefer the state-based triggers; this one is for what state does not show, such as failed mounts |
| `custom_condition` | A CEL expression you write over `object` has been true for `for_minutes`, such as `object.status.?availableReplicas.orValue(0) < object.spec.replicas` on Deployments. It must compile and return a bool when the watch starts, and an evaluation error counts as false |
| `resource_not_ready` | A custom resource from `resources` or an enabled profile has been `not_ready`, `stalled`, `stuck_in_progress` or `stuck_terminating`, as the status table above reads it, for `for_minutes`. `kinds` narrows it to some kinds, `ignore_reasons` drops condition reasons such as Flux's `DependencyNotReady`, and suspended objects are left out unless `include_suspended` is set. The clock starts at the condition's own last transition, so a restart of the runner does not reset it |

Each event fires once per object and condition while it holds, and can fire again after it clears. Its facts are fixed: `kind`, `namespace`, `name`, `workload`, `condition`, `reason`, `pods_affected` or `count`, `restart_count` where relevant, and `since`; `resource_not_ready` adds `api_group`, `generation`, `observed_generation` and `suspended`, and names objects of a profile by its own target kind, such as `flux/kustomization`, and any other custom resource as `kubernetes/customresource`. Free text, such as an event message, travels only in the untrusted `detail`.

Triggers watch the namespaces in `tools.namespaces`, or fewer. Nodes, and watching every namespace, need the chart's `triggers.clusterWide`.
