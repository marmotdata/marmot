---
title: Act on a Kubernetes cluster
description: Give Marmot's Kubernetes tools the access they need, with a runner of your own or with the one that comes with Marmot.
---

import { Steps, Step, TipBox } from '@site/src/components/Steps';

# Act on a Kubernetes cluster

Let people in [Ask Marmot](../plugin-tools.md), agents and [tasks](../Cloud/Tasks/index.md) read a workload's status and logs and propose fixes for people to approve. The tools run in a [runner](../Configure/serving-plugins.md), which connects out to Marmot and holds the access to your cluster.

## Choose a runner

| | A runner of your own | The runner that comes with Marmot |
| --- | --- | --- |
| Who gets the access | A service account that only the runner uses | The whole Marmot server |
| What it can reach | The namespaces you list, and nodes if you allow it | The namespace Marmot runs in |
| What holds it to the tools' own changes | An admission policy in the cluster | Marmot's checks alone |
| What you set up | A chart, a policy and a Deployment | One chart value |

A runner of your own is the safer choice, and the only one on Marmot Cloud. The rest of this page sets one up. For a self-hosted Marmot whose tools only need to read, the [built-in runner](#use-the-runner-that-comes-with-marmot) is quicker.

## Before you start

- You can install a Helm chart in the cluster and create a namespace.
- The cluster can reach Marmot on port 443 and on the serve port, 8443.
- You have a Marmot service account with **Serve ingestion** (`ingestion:serve`) and its API key. See [Serve queries from your network](serve-queries.md#serve-the-source).
- On a self-hosted Marmot, [serving is turned on](serve-queries.md#serve-the-source).
- To use the tools from tasks, tasks are turned on for your instance.

## How it works

A chart gives the runner's service account only the access each tool needs, and an admission policy refuses any other change from it. The runner's policy file then names the reads, tools and triggers it serves and how many people must approve each change.

## Set it up

<Steps>
<Step title="Install the tools chart">

The chart creates the runner's service account, a Role in each namespace you list and the admission policy. List the namespaces tools may touch:

```bash
helm install marmot-tools marmotdata/marmot-kubernetes-tools \
  --namespace marmot --create-namespace \
  --set serviceAccount.name=marmot-tools \
  --set discovery.enabled=true \
  --set 'namespaces={payments,checkout}'
```

Scale, restart, the reads and namespaced triggers are on by default. Changing images, cordoning nodes and triggers that watch nodes or every namespace are off. Turn them on with `tools.setImage`, `tools.cordon` and `triggers.clusterWide`. `discovery.enabled` lets the pipeline catalog the same namespaces with this account. Every value is in the [runner reference](../Configure/serving-reference.md#kubernetes-tools-chart).

</Step>
<Step title="Write the pipeline">

The pipeline catalogs the cluster and sets the plugin's own limits on tools. Keep `tools.namespaces` the same as the chart's `namespaces`:

```yaml
name: prod-cluster
runs:
  - kubernetes:
      cluster_name: prod-cluster
      namespaces: [payments, checkout]
      tools:
        namespaces: [payments, checkout]
        max_replicas: 10
      queryable: true
```

The source takes the pipeline's name, so people and tasks see it as `prod-cluster`. Run in the cluster as the chart's service account, the plugin needs no host or token.

</Step>
<Step title="Write the runner's policy">

The policy names every read, tool and trigger the runner serves. Anything it leaves out is refused, whatever Marmot asks:

```yaml
approvals:
  trust: marmot
  max_age: 15m
sources:
  prod-cluster:
    query: false
    tools:
      workload_status: {}
      pod_logs: {}
      recent_events: {}
      rollout_restart:
        approvals: 1
      scale:
        approvals: 2
        params:
          namespace: {values: [payments]}
          replicas: {min: 1, max: 5}
    triggers:
      workload_unhealthy:
        params:
          namespaces: [payments, checkout]
          conditions: [crash_looping, oom_killed]
          for_minutes: 10
        cooldown: 30m
```

This runner lets people and tasks read status, logs and events, restart a workload with 1 approval and scale one in `payments` between 1 and 5 replicas with 2 approvals. It tells Marmot when a workload has been crash looping or running out of memory for 10 minutes. To let people [approve changes in advance](../approve-changes.md#approve-in-advance), add `standing: true` under `approvals`.

</Step>
<Step title="Start the runner">

Run it as a Deployment in the `marmot` namespace with the chart's service account, `marmot-tools`. Keep the API key in a Secret and the pipeline and policy in a ConfigMap:

```yaml
apiVersion: apps/v1
kind: Deployment
metadata:
  name: marmot-runner
  namespace: marmot
spec:
  replicas: 1
  selector:
    matchLabels: {app: marmot-runner}
  template:
    metadata:
      labels: {app: marmot-runner}
    spec:
      serviceAccountName: marmot-tools
      containers:
        - name: runner
          image: ghcr.io/marmotdata/marmot:<version>
          args:
            - plugin
            - -c=/etc/marmot/pipeline.yaml
            - --serve
            - --allow-tools
            - --policy=/etc/marmot/policy.yaml
            - --audit-log=/var/log/marmot/audit.jsonl
          env:
            - name: MARMOT_HOST
              value: https://<instance>.marmotdata.cloud
            - name: MARMOT_API_KEY
              valueFrom:
                secretKeyRef: {name: marmot-runner, key: api-key}
          volumeMounts:
            - {name: config, mountPath: /etc/marmot}
            - {name: audit, mountPath: /var/log/marmot}
      volumes:
        - name: config
          configMap: {name: marmot-runner}
        - name: audit
          persistentVolumeClaim: {claimName: marmot-runner-audit}
```

`--allow-tools` turns on reads, tools and triggers, and needs `--audit-log`. Keep the audit log on a volume that outlives the pod, because the runner uses it to refuse an approval used before a restart.

</Step>
<Step title="Optional: pin the plugin's tools">

When the runner starts, it logs the digest of the plugin's tools. Copy it into the policy so a plugin upgrade that changes any tool, down to one bound, is refused until you review it:

```yaml
sources:
  prod-cluster:
    manifest: sha256:<digest>
```

</Step>
</Steps>

## Check that it worked

In Ask Marmot, ask for the status of a workload in one of your namespaces. The answer comes from the cluster. The pipeline's **Tools** tab says **This pipeline has its own runner** and lists what your policy allows.

With tasks:

1. Open **Tasks** and select **New task**. **For your cluster** offers **Restart crash-looping deployments**.
2. Select **Start from scratch**, then choose **When something happens**. Under **Where from**, `prod-cluster` shows **Set up**.
3. Continue to **What may it do?**. It lists **Offered by the runner for prod-cluster**, with the reads and the tools your policy allows.

To check the runner's own record:

```bash
marmot ingest verify-audit-log /var/log/marmot/audit.jsonl
```

## Change a container image

`set_image` changes the image of one container of a Deployment, StatefulSet or DaemonSet. Turn on `tools.setImage` in the chart and name `set_image` in the runner's policy. The admission policy then admits a new image for one container and refuses every other change to the pod template, except a restart.

Whoever may use it decides what code runs with that workload's service account and Secrets, so ask for an approval.

## Change a managed workload

Marmot refuses to change a workload that something else defines, because the change would be undone. The refusal names the manager and where to make the change:

| Managed by | Make the change in |
| --- | --- |
| Flux or Argo CD | The Git repository or other source it deploys from |
| Helm | The chart's values, then run `helm upgrade` |
| Terraform, Pulumi or kapp | The code or files it applies |
| An operator | The custom resource that owns the workload |
| Another tool named in the `app.kubernetes.io/managed-by` label | That tool |

You can still restart what Flux, Argo CD or Helm manages, because they leave a restart in place.

To change such workloads directly anyway, set `tools.allow_gitops_managed: true` in the pipeline. It covers every manager in the table. The next sync or upgrade can undo the change, and with Helm 4 the next `helm upgrade` can fail with a conflict until you add `--force-conflicts`. Turn the setting off again afterwards and make the same change where the workload is defined. For one urgent change, use the tools below. See [break-glass changes](../approve-changes.md#break-glass-changes).

### In an emergency

The break-glass tools `break_glass_scale`, `break_glass_set_image` and `break_glass_rollout_undo` change a managed workload while the ordinary tools stay refused. They carry the highest risk, so each change needs the approvals for that. To switch them on:

1. Set `tools.break_glass: true` in the pipeline.
2. Turn on `tools.breakGlass` in the chart.
3. Name the tools in the runner's policy.

The chart's admission policy refuses `break_glass_rollout_undo`, unless the rollback changes a single image. Use `break_glass_set_image` with the previous image instead.

The manager can still undo the change, within a minute for some. Make the same change where the workload is defined. The workload carries a `marmot.io/break-glass` annotation that names the run.

## Use the runner that comes with Marmot

When Marmot runs in the cluster from its [Helm chart](../Deploy/Helm.md), it can use its own service account for the tools. The access covers only the namespace Marmot is installed in, and it's off by default. Name the tools to grant access for:

```yaml
localRunner:
  kubernetesTools: [workload_status, pod_logs, recent_events]
```

This grants access and switches nothing on. Then [switch the tools on](../plugin-tools.md) for a pipeline that signs in as the service account of the cluster it runs in. The chart needs `serviceAccount.automount`, which is on by default.

| Tools | Names |
| --- | --- |
| Reads | `workload_status`, `pod_logs`, `recent_events`, `flux_status`, `flux_list` |
| Changes | `scale`, `rollout_restart`, `rollout_undo`, `suspend_cronjob`, `resume_cronjob` |
| Flux changes | `reconcile`, `suspend`, `resume` |

The chart refuses `cordon` and `uncordon`, because nodes need access to the whole cluster.

<TipBox variant="warning" title="A change tool gives the server far more than that change">
Every part of the Marmot server gets this access, including every plugin it runs. Kubernetes can't limit it to one field, so whoever may change a workload can run any image in the namespace and read any Secret there, Marmot's encryption key included. For changes, use a runner of your own.
</TipBox>

## Troubleshooting

| What you see | What to do |
| --- | --- |
| `--allow-tools needs --audit-log` | Add `--audit-log` with a writable path. |
| `tool "<name>" is not in the plugin's manifest` or `has no parameter` | The policy names something the plugin doesn't offer. Check the spelling against the [plugin's tools](https://plugins.marmotdata.io). |
| The Marmot chart fails with `cordon changes nodes` | The Marmot chart never grants access to nodes. Use a runner of your own. |
| `no approvers configured: the policy has no approvals section` | Add `approvals: {trust: marmot}` to the policy. |
| `the plugin's manifest is sha256:…, and the policy pins sha256:…` | The plugin's tools changed since you pinned them. Review what changed, then copy the new digest into `manifest`. |
| A tool is listed under **Not allowed by the runner** | The policy doesn't name it. Add it and restart the runner. |
| An approved change fails with `forbidden` | The chart doesn't grant it, or the namespace isn't in the chart's `namespaces`. Upgrade the chart with the same namespaces as the pipeline. |
| An approved change fails with `denied request` from the admission policy | The change touches more than the tool may, or the object lacks a label in `selector`. |
| A change is refused because the object is managed by something else | Make it where the refusal says. See [Change a managed workload](#change-a-managed-workload). |
| `getting configured namespace "<name>"` … `forbidden` when the pipeline runs | Upgrade the chart with `discovery.enabled=true`. |
| The run warns `The plugin may not get …` or `The plugin may not list …` | Upgrade the chart with `discovery.enabled=true`. |
| A change says **Out of date** | The object's settings changed since the plan. Select **Plan again** on the change, then approve the new plan. |

## Next steps

- [Approving changes](../approve-changes.md): who approves what someone asks for in Ask Marmot.
- [Create a task](../Cloud/Tasks/create-a-task.md): start a task when a workload keeps crashing.
- [Approve changes from tasks](../Cloud/Tasks/approve-changes.md): review, approve and undo what tasks propose.
- [Runner reference](../Configure/serving-reference.md): every trigger, policy key and chart value.
