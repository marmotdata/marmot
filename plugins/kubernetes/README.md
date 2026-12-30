The Kubernetes plugin catalogues a cluster's namespaces, services, deployments, stateful sets, cron jobs and, optionally, pods. Namespaces contain their resources, services link to the workloads they select, and workloads to their pods. Cron jobs carry run history from their recent jobs, so the catalog shows whether the nightly job succeeded; one-off Jobs are never catalogued. With a cluster name set, a cluster asset is the root of the tree.

Any other resource type, usually a CRD, can be catalogued too, with its health read kstatus-style from its status conditions, and linked to what it owns through owner references. The `flux` profile adds Flux's sources, Kustomizations and HelmReleases, links each source to what reads it and each Kustomization or HelmRelease to what it deploys, and adds Flux tools.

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
    resources: ["deployments", "statefulsets", "daemonsets", "replicasets"]
    verbs: ["get", "list"]
  - apiGroups: ["batch"]
    resources: ["cronjobs", "jobs"]
    verbs: ["get", "list"]
```

The tools that read logs and events need these rules too. Discovery doesn't use them:

```yaml
  - apiGroups: [""]
    resources: ["pods/log"]
    verbs: ["get"]
  - apiGroups: [""]
    resources: ["events"]
    verbs: ["get", "list"]
```

`list_unhealthy` reads with the first role. To have it list nodes as well, add this rule to a ClusterRole. Without it the tool says that nodes were not read:

```yaml
  - apiGroups: [""]
    resources: ["nodes"]
    verbs: ["list"]
```

Logs can hold passwords and personal data. Marmot hides what looks like a credential, and can miss one. In a ClusterRole these rules cover every namespace. To allow only some, leave them out of the ClusterRole and create this Role in each namespace instead, with a RoleBinding to the same identity:

```yaml
apiVersion: rbac.authorization.k8s.io/v1
kind: Role
metadata:
  name: marmot-logs
  namespace: <namespace>
rules:
  - apiGroups: [""]
    resources: ["pods/log"]
    verbs: ["get"]
  - apiGroups: [""]
    resources: ["events"]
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

The `resource_not_ready` trigger also needs `watch` on those types. Types the cluster does not serve are skipped quietly.

When the role may not read a kind or a configured namespace, the run reads the rest and ends with a warning that names what is missing. Marmot keeps what earlier runs found there. With `discover_namespaces` off it keeps that kind in every namespace, including objects deleted since. If you never want to allow the read, turn that kind off, or leave the namespace out with `namespaces` or `exclude_namespaces`, and the next run that reads everything else removes what was kept. The run fails when nothing can be read.

## Sign in with Marmot's identity

Inside a cluster with no connection settings, the plugin uses the pod's service account. Elsewhere it uses a kubeconfig, a service account token or Marmot's identity. For Marmot's identity, the API server must trust Marmot as a JWT issuer, which takes structured authentication (Kubernetes 1.30 or later) and an API server that can fetch Marmot's keys. The form shows this file with your values filled in:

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

The API server caps a service account token's lifetime whatever `kubectl create token --duration` asks for, so a scheduled pipeline fails once it expires. For unattended discovery, prefer in-cluster sign-in or Marmot's identity, or rotate the token on a schedule.

## Links from other systems

Marmot links whatever names a Service by its address to that Service, such as a Grafana data source with the address `loki.monitoring.svc:3100`. A Service is known by its names and IP addresses in the cluster and by the address its load balancer was given, unless that is a host name copied from an annotation. External names, external IPs, annotations, ingress hosts and UDP ports are not used.

Dashboards and alert rules whose queries name a namespace, Deployment, StatefulSet or CronJob are linked to it, in the cluster that serves the Prometheus or Loki they ask. When queries name the cluster as well, set `cluster_name` to the value of their `cluster` label.

Clusters are told apart by the ID of the namespace `kube-system`, so the role above needs `get` on namespaces. Without it, only public load balancer addresses are linked.

Two clusters need a name each, set as `cluster_name` or `zone`. Without one, Services of the same namespace and name are one asset in the catalog, and Marmot links nothing to it.

## Who manages a workload

Each workload lists what defines it in `managed_by`: Flux, Argo CD, Helm, Terraform, Pulumi, kapp, the custom resource that owns it, or whatever its `app.kubernetes.io/managed-by` label names. A pod takes the list of the workload it belongs to. The list comes from labels, annotations, field managers and owner references on the object, so it has limits:

- A name longer than 63 characters is left out. The manager is still listed.
- `kubectl apply` from a repository, or Kustomize without its `managedByLabel` or `originAnnotations` build option, leaves no name on the object. The list is then empty.
- An operator that sets neither an owner reference nor that label leaves the list empty too.
- A manifest copied from a Helm release or a Flux Kustomization keeps their marks, and the copy counts as managed until you remove them.

Flux, Argo CD, Helm and Kustomize leave a restart in place, so it is allowed on what they manage and the plan names them.

## Workloads that share an MRN

An MRN joins namespace and name with a hyphen, so two workloads of one kind such as `pay/ments-api` and `pay-ments/api` get the same MRN and share one asset.

## See what is unhealthy

`list_unhealthy` lists what Kubernetes itself says is wrong now, and while it is switched on Marmot reads it about once a minute to tell which assets have something wrong. On a pipeline whose tools were switched on before the plugin had it, it stays off until an administrator switches on **List what is unhealthy** on the pipeline's **Tools** tab.

| It says | When |
| --- | --- |
| `crash_looping` | A container keeps stopping and Kubernetes waits before it starts it again. It stays listed until the container has run for 10 minutes, which is when Kubernetes forgets the earlier stops |
| `image_pull_failing` | An image can't be pulled |
| `oom_killed` | A container was killed for using too much memory and is down |
| `rollout_stuck` | A deployment missed its progress deadline. A rollout under way isn't listed |
| `unschedulable` | No node can take a pod. In a rollout it is listed once the deployment missed its progress deadline, and at once when a deployment whose rollout was done is unavailable. Other pods are listed after 5 minutes, when the scheduler tries again by itself |
| `config_error` | A container can't be made, for example because a config map, a secret or a key in one is missing |
| `not_starting` | A pod's containers can't start because its volumes or its network aren't there, for longer than the 2 minutes the kubelet waits for volumes. A missing secret or config map that is mounted as a volume shows up here. Needs Kubernetes 1.29 or later |
| `job_failed` | A job failed, or the last job of a cron job to finish did |
| `node_unhealthy` | A node isn't ready, is under pressure or has no network |

It gives a start time only where Kubernetes does, which it doesn't for `crash_looping`, `image_pull_failing` and `config_error`. `message` holds what the scheduler says, or the name of what is missing. It never holds the value of a setting. On a cluster with more than 400 problems, or 50,000 objects of one kind, it says that the list is cut short, and Marmot then takes nothing for over.

## Tools and triggers

No tool reads a Secret, reaches into a pod, or creates or deletes anything. A change to a managed object is refused unless allowed, because the manager would undo it. Changes use the field manager `marmot` and leave `marmot.io/origin` and `marmot.io/actor` annotations.

The break-glass tools `break_glass_scale`, `break_glass_set_image` and `break_glass_rollout_undo` change a managed object anyway, in an emergency. They are off until you set `tools.break_glass`, carry the highest risk and leave a `marmot.io/break-glass` annotation. The manager may still undo the change, so also make it where the object is defined.

The [`marmot-kubernetes-tools` chart](https://github.com/marmotdata/marmot/tree/main/charts/marmot-kubernetes-tools) creates a service account with the access most built-in tools need, and an admission policy that refuses anything else from it. `set_image` is off there until you turn on `tools.setImage`, and break-glass until you turn on `tools.breakGlass`. `rollout_undo` and `break_glass_rollout_undo` are not covered, because the admission policy cannot tell a rollback from any other change to a pod template. It does not cover the Flux tools yet: they need `get` and `patch` on the Flux types above. `patch` lets its holder change any field of them, so bind it only to the runner's service account, and only in the namespaces the tools may change. Triggers on nodes, or on every namespace, need the chart's `triggers.clusterWide`.
