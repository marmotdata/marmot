# marmot-kubernetes-tools

Gives a Marmot runner of your own exactly the access the Kubernetes plugin's tools need in your cluster, and an admission policy that holds it to the changes those tools make.

## When to use it

Kubernetes tools can run in two places:

- **A runner of your own**, started with `marmot ingest --serve`, which is what this chart is for. Only the runner's ServiceAccount gets the access, in the namespaces you list, and an admission policy refuses everything but the tools' own changes. Even a runner that misbehaves, or a token taken from it, can do no more than what is listed here. This is the safer choice.
- **The runner that comes with Marmot**, when you install Marmot with the `marmot` chart and set its `localRunner.kubernetesTools`. The whole Marmot server gets the access, in the namespace it runs in, and no admission policy limits it. You don't need this chart for that.

## Install

```bash
helm install marmot-tools ./charts/marmot-kubernetes-tools \
  --namespace marmot --create-namespace \
  --set 'namespaces={payments,orders}'
```

Run the runner as the ServiceAccount this creates, or give it a token for that ServiceAccount. The admission policy recognises the runner by that ServiceAccount's username, so any other identity is not covered by it.

Keep `namespaces`, `maxReplicas` and `selector` in step with the plugin's `tools.namespaces`, `tools.max_replicas` and `tools.selector`. The plugin refuses first, with a clearer error; the cluster refuses as well.

## What is granted

One Role and RoleBinding in each namespace in `namespaces`, with only what the switched on verbs need:

| Verb | Resources | Access |
| --- | --- | --- |
| `scale` | Deployments, StatefulSets | get, list, watch, patch |
| | HorizontalPodAutoscalers | get, list, to warn when one would override a scale |
| `rollout_restart` | Deployments, StatefulSets, DaemonSets | get, list, watch, patch |
| `set_image`, off by default | Deployments, StatefulSets, DaemonSets | get, list, watch, patch |
| `break_glass_scale`, `break_glass_set_image`, off by default | Deployments, StatefulSets, DaemonSets | get, list, watch, patch |
| | HorizontalPodAutoscalers | get, list |
| `suspend_cronjob`, `resume_cronjob` | CronJobs | get, list, watch, patch |
| `workload_status`, `pod_logs`, `recent_events` (`tools.observe`) | Pods, Events (core and `events.k8s.io`) | get, list, watch |
| | `pods/log` | get |
| | Deployments, StatefulSets, DaemonSets, Jobs, CronJobs | get, list |
| Triggers (`triggers.enabled`) | Pods, Events, PersistentVolumeClaims, ReplicaSets, Deployments, StatefulSets, DaemonSets, Jobs, CronJobs, HorizontalPodAutoscalers | get, list, watch |
| Discovery (`discovery.enabled`) | The namespace itself | get |
| | Services, Pods, Deployments, StatefulSets, DaemonSets, ReplicaSets, Jobs, CronJobs | get, list |

`discovery.enabled` is off by default. Turn it on when the pipeline signs in as this ServiceAccount, since its runs read what the tools never do and fail without it.

With `tools.cordon` on, one ClusterRole grants get, list, watch and patch on Nodes, since nodes belong to no namespace. List lets the plugin refuse to cordon the last schedulable node.

With `triggers.clusterWide` on, a second ClusterRole grants the triggers' get, list and watch across the whole cluster, and on Nodes. It is needed for `node_unhealthy`, a `custom_condition` on nodes, and any trigger watching every namespace rather than those in `namespaces`. It lets the runner read the status of every pod in the cluster, though still no Secret and no log, so it is off by default.

The reads and triggers write nothing, so the admission policy below does not concern them.

Nothing else is granted. In particular there is no access to Secrets, no create or delete on anything, no writes to pods, no `exec`, `attach` or `portforward`, no `log` unless `tools.observe` is on, no RBAC, and no `escalate`, `bind` or `impersonate`. The `scale` subresources are not granted either: the plugin writes the replica count on the workload itself, so the same write carries its audit annotations and the admission policy sees the whole object.

## What the admission policy refuses

A ValidatingAdmissionPolicy, bound to every namespace but matching only requests from the runner's ServiceAccount, so nothing else in the cluster is affected. It compares the whole object, key by key, with what it was, and admits a change only in:

| Switched on | Fields that may differ |
| --- | --- |
| any | the `marmot.io/origin` and `marmot.io/actor` annotations, which record the run and the person behind each change |
| `tools.scale` | `spec.replicas` of a Deployment or StatefulSet |
| `tools.rolloutRestart` | the pod template's `kubectl.kubernetes.io/restartedAt` annotation |
| `tools.setImage` | the `image` of one container or init container |
| `tools.breakGlass` | the `marmot.io/break-glass` annotation and, in a change that gives it a new value for the run in `marmot.io/origin`, `spec.replicas` and the `image` of one container |
| `tools.cronJobs` | `spec.suspend` of a CronJob |
| `tools.cordon` | `spec.unschedulable` of a node |

Everything else is refused, fields that a later Kubernetes adds included. So are creating and deleting, writing through a subresource, more than `maxReplicas` replicas and an object without every label in `selector`.

The runner writes as the field manager `marmot`, and only the fields in the table can become its own. What the other managers in `metadata.managedFields` own stays theirs. Kubernetes keeps ten managers that wrote by an update and merges the oldest when one more comes, which the policy refuses. A tool therefore fails on an object that has ten and not `marmot` among them, until you remove one of them from `metadata.managedFields`.

If the policy cannot be evaluated, the change is refused. The policy is cluster-scoped and named `<namespace>.<release name>-marmot-kubernetes-tools`.

Helm creates the policy after the access it limits, and the API server takes a few seconds to act on it. Start the runner after the chart is installed. With `admissionPolicy.enabled=false` nothing holds the runner to these fields, and the chart prints a warning when a tool that changes objects is on.

### Changing an image

With `tools.setImage` on, the policy compares the whole pod template and admits a new image for one container and nothing else. It does not judge the image: whoever may use `set_image` can run any image with the service account, Secrets and volumes of the workload it changes. Leave it off where that is too much.

### Break-glass changes

The plugin's break-glass tools change an object that Flux, Argo CD, Helm or something else manages, in an emergency. They need `tools.breakGlass` here and `tools.break_glass` on the pipeline, and are off in both. Each change writes a new value into `marmot.io/break-glass`, with the run it was made for, and the policy refuses that annotation while `tools.breakGlass` is off.

The policy doesn't judge who manages an object: the plugin does that, and refuses its ordinary tools there. Whoever holds the runner's token can write the annotation too. So `tools.breakGlass` gives the token what `tools.scale` and `tools.setImage` give together.

### Rolling back

The chart does not grant `rollout_undo` or `break_glass_rollout_undo`, and its admission policy refuses the pod template change they make, unless it comes to no more than one image that may change. A rollback restores an earlier template, and admission cannot see a Deployment's history, so it cannot tell a genuine rollback from a new image or a privileged sidecar. In a test against a real API server, a rule that only kept the pod's identity, volumes and security context fixed still let the service account add a privileged container. Roll back through Git or by hand.

## Requirements

Kubernetes 1.30 or later, where ValidatingAdmissionPolicy is generally available.

## Values

| Value | Default | Meaning |
| --- | --- | --- |
| `serviceAccount.create` | `true` | Create the runner's ServiceAccount |
| `serviceAccount.name` | `<release name>-marmot-kubernetes-tools` | Name of the ServiceAccount |
| `serviceAccount.annotations` | `{}` | Annotations, for example for cloud workload identity |
| `namespaces` | `[]` | Namespaces tools may change; required for any namespaced verb |
| `tools.scale` | `true` | Grant `scale` |
| `tools.rolloutRestart` | `true` | Grant `rollout_restart` |
| `tools.setImage` | `false` | Grant `set_image` |
| `tools.breakGlass` | `false` | Grant `break_glass_scale` and `break_glass_set_image` |
| `tools.cronJobs` | `true` | Grant `suspend_cronjob` and `resume_cronjob` |
| `tools.cordon` | `false` | Grant `cordon` and `uncordon` |
| `tools.observe` | `true` | Grant the reads `workload_status`, `pod_logs` and `recent_events` |
| `triggers.enabled` | `true` | Grant what triggers watch, in each namespace in `namespaces` |
| `triggers.clusterWide` | `false` | Grant it across the cluster, and Nodes, through a ClusterRole |
| `discovery.enabled` | `false` | Grant what the pipeline's own runs read, in each namespace in `namespaces` |
| `maxReplicas` | `20` | Highest replica count admitted, from 1 to 1000 |
| `selector` | `{}` | Labels every changed object must carry, nodes included |
| `admissionPolicy.enabled` | `true` | Install the admission policy |
