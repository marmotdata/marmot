The Kubernetes plugin catalogues a cluster's namespaces, services, deployments, stateful sets, cron jobs and, optionally, pods. Namespaces contain their resources, services link to the workloads they select, and workloads to their pods. Cron jobs carry run history from their recent jobs, so the catalogue shows whether the nightly job succeeded; one-off Jobs are never catalogued. With `cluster_name` set, a Cluster asset is the root of the tree.

Any other resource type, usually a CRD, can be catalogued too, with its health read kstatus-style from its status conditions, and linked to what it owns through owner references. Profiles add built-in knowledge of a family of CRDs: the `flux` profile catalogues Flux's sources, Kustomizations and HelmReleases, links each source to what reads it and each Kustomization or HelmRelease to what it deploys, and adds Flux tools.

For EKS and GKE, which sign in with cloud IAM, use the EKS and GKE plugins: they run this plugin's discovery.

## Required permissions

Bind a read-only role to the identity the plugin uses:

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

Custom resources need `get` and `list` on their own types. For the `flux` profile, add:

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

The `resource_not_ready` trigger also needs `watch` on those types. Types the role cannot read are skipped with a warning; types the cluster does not serve are skipped quietly.

## Signing in

Inside a cluster with no connection settings, the plugin uses the pod's service account. Elsewhere it uses a kubeconfig, a service account token, or Marmot's identity.

### Marmot's identity

The API server must trust Marmot as a JWT issuer, which takes structured authentication (Kubernetes 1.30 or later) and an API server that can fetch Marmot's keys. The form shows this file with your values filled in:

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

Pass it to the API server with `--authentication-config`, which cannot be combined with the `--oidc-*` flags, then bind the user `marmot:pipeline:<pipeline-name>` to the read-only role.

### Service account token

```bash
kubectl create serviceaccount marmot-discovery
kubectl create clusterrolebinding marmot-discovery \
  --clusterrole=marmot-discovery --serviceaccount=default:marmot-discovery
kubectl create token marmot-discovery --duration=48h
```

The API server caps a token's lifetime whatever `--duration` asks for, so a scheduled pipeline fails once it expires. For unattended discovery, prefer in-cluster sign-in or Marmot's identity, or rotate the token on a schedule.

## Tools

Tools run on a runner (`marmot ingest --serve --allow-tools`) whose policy names each one. Every change is previewed with a server-side dry run and runs only if the object is still as previewed. Changes use the field manager `marmot` and leave `marmot.io/origin` and `marmot.io/actor` annotations. No tool reads a Secret, reaches into a pod, or creates or deletes anything.

- `scale`: set a Deployment's or StatefulSet's replicas, up to `tools.max_replicas`.
- `rollout_restart`: restart a Deployment's, StatefulSet's or DaemonSet's pods with a rolling update.
- `rollout_undo`: restore a Deployment's pod template from an earlier revision.
- `cordon`, `uncordon`: stop or let a node accept new pods.
- `suspend_cronjob`, `resume_cronjob`: stop or let a CronJob start new runs.
- `reconcile`, `suspend`, `resume`: reconcile a Flux source, Kustomization or HelmRelease now, or set its `spec.suspend`, as the `flux` CLI does. Needs the `flux` profile.

Reads, which need no approval but must still be named in the policy:

- `workload_status`: a workload's replica counts, conditions and failing pods.
- `pod_logs`: a container's last lines, with credentials redacted.
- `recent_events`: a namespace's or object's newest events.
- `flux_status`, `flux_list`: a Flux object's health and events, or the Flux objects that are not Ready.

Objects that Flux or Argo CD manage are refused, since their changes belong in Git and the next reconcile would revert them; the Flux tools act only on Flux's own objects. Without `tools.namespaces`, tools may change every namespace except `kube-system`, `kube-public` and `kube-node-lease`. Logs, events and condition messages are marked untrusted, and redaction is a safeguard, not a guarantee.

The [`marmot-kubernetes-tools` chart](https://github.com/marmotdata/marmot/tree/main/charts/marmot-kubernetes-tools) creates a service account with exactly the access the built-in tools need, and an admission policy that refuses anything else from it. It does not cover the Flux tools yet: they need `get` and `patch` on the Flux types above. `patch` lets its holder change any field of them, so bind it only to the runner's service account, and only in the namespaces `tools.namespaces` names.

## Triggers

Triggers watch the cluster and report what goes wrong. They only read, and which ones run, with every parameter, comes from the runner's own policy.

- `workload_unhealthy`: a workload or its pods crash-looping, failing to pull images, out of memory, unschedulable, not ready or stuck rolling out.
- `node_unhealthy`: a node not ready, under pressure or cordoned.
- `warning_events`: repeated Warning events of a listed reason.
- `custom_condition`: a CEL expression over an object holds.
- `resource_not_ready`: a custom resource not ready, stalled or stuck. Use `ignore_reasons: ["DependencyNotReady"]` so a failing Kustomization does not also fire for every one waiting on it.

Triggers watch the namespaces in `tools.namespaces`. Nodes, and watching every namespace, need the chart's `triggers.clusterWide`.
