The Argo plugin reads the REST APIs of Argo Workflows and Argo CD. Each is optional: set `workflows_url`, `argocd_url` or both.

From Argo Workflows it catalogues workflow templates, cluster workflow templates and cron workflows, with their entrypoint, a summary of their templates, their declared parameters and, for cron workflows, the schedule. From Argo CD it catalogues applications, with their source repository, path and target revision and their destination cluster and namespace, and projects. Sync status, health, schedules' last runs and other values that change between runs are left out of the catalog; the read tools return them.

Lineage:

- Template DEPENDS_ON template, cron workflow or workflow template that references it, through `templateRef` in steps and DAG tasks or `workflowTemplateRef`.
- Template DEPENDS_ON cron workflow, and child template DEPENDS_ON parent template, found from the labels and owners of recent workflows. Only those links are kept from workflows, at most `recent_workflows` of them per kind.
- Project CONTAINS application.
- Git repository FEEDS application, for GitHub and GitLab repositories.
- Application DEPLOYS the Kubernetes namespace it targets and the namespaces, Deployments, StatefulSets, Services and CronJobs it manages.

Links are only drawn between templates and cron workflows catalogued in the same run.

## MRNs

| Asset | MRN |
|---|---|
| Workflow template | `mrn://asset/workflowtemplate/argo-workflows/<namespace>.<name>` |
| Cluster workflow template | `mrn://asset/clusterworkflowtemplate/argo-workflows/<name>` |
| Cron workflow | `mrn://asset/cronworkflow/argo-workflows/<namespace>.<name>` |
| Application | `mrn://asset/application/argo-cd/<namespace>.<name>` |
| Project | `mrn://asset/appproject/argo-cd/<name>` |

Kubernetes objects and repositories get the identity their own plugin gives them, so the lineage joins what those plugins catalogue:

| Target | MRN |
|---|---|
| Kubernetes object | `mrn://asset/<kind>/kubernetes/<namespace>-<name>`, or `<cluster-name>-<namespace>-<name>` when the Kubernetes pipeline sets `cluster_name`; a namespace is `<namespace>` |
| GitHub repository | `mrn://asset/repository/github/<owner>.<repo>` |
| GitLab repository | `mrn://asset/repository/gitlab/<host>.<group>.<project>` |

github.com and gitlab.com are recognised. For GitHub Enterprise Server or a self-managed GitLab, name the host in `git_providers`. Repositories on other hosts and Helm or OCI chart sources get no lineage.

## Zones

Name the zone of each destination cluster's Kubernetes pipeline in `cluster_zones`, keyed by the destination's server URL or name, and the zone of each Git host's pipeline in `git_zones`. A destination without an entry carries its API server's host and port as a hint, and Marmot picks the zone the Kubernetes pipeline that connected to that address binds. If that pipeline sets `cluster_name`, name it in `cluster_names` too.

```yaml
cluster_zones:
  "https://kubernetes.default.svc": prod
  staging: staging
cluster_names:
  "https://kubernetes.default.svc": prod-eu
git_providers:
  git.example.com: GitLab
git_zones:
  git.example.com: internal
```

## Signing in

Argo Workflows takes a bearer token in `workflows_token`, usually a Kubernetes service account token when the server runs with `--auth-mode=client`. Leave it empty for a server running with `--auth-mode=server`. The token needs to list workflow templates, cron workflows and workflows in the namespaces to read, and cluster workflow templates unless `include_cluster_templates` is off. With `namespaces` empty the plugin lists every namespace the token can see.

Argo CD takes an API token in `argocd_token`: generate one for a local account with the `apiKey` capability, or for a project role. Discovery and the read tools need `get` on applications and projects; the write tools need `sync` and `get` on the applications they act on.

Both servers can sit behind a path prefix, such as `https://tools.example.com/argo-cd`. For a server whose certificate a private authority signed, put that authority's certificate in `ca_cert`.

There is no "Connect to Argo" sign-in. Argo CD and Argo Workflows sign people in through their own Dex or OIDC set-up, which differs per installation and gives short-lived browser sessions rather than tokens for automation, so the plugin takes API tokens.

A read that fails for any list fails the run, so a denied read never empties what the catalog holds.

## Tools

| Tool | Risk | What it does |
|---|---|---|
| `get_workflow` | Read | Returns a workflow's phase, progress, times, message and failed steps |
| `list_template_workflows` | Read | Returns the most recent workflows started from a template, newest first |
| `get_application_status` | Read | Returns an application's sync status, health, last operation and the resources that are not synced or healthy |
| `list_application_history` | Read | Returns an application's most recent deployments and the revision each deployed |
| `submit_workflow` | Costly, irreversible | Starts one workflow from a template, with `name=value` parameters checked against the ones the template declares and its enums; executing the same plan again from the same task run starts no second workflow |
| `suspend_workflow` | Bounded, reversible | Suspends a running workflow; undone by `resume_workflow` |
| `resume_workflow` | Bounded, reversible | Resumes a suspended workflow; undone by `suspend_workflow` |
| `stop_workflow` | Costly, irreversible | Stops a running workflow; its exit handlers still run |
| `terminate_workflow` | Destructive, irreversible | Terminates a running workflow without running its exit handlers |
| `resubmit_workflow` | Costly, irreversible | Starts a new workflow from a failed one; refused once it has been resubmitted |
| `suspend_cron_workflow` | Bounded, reversible | Suspends a cron workflow's schedule; undone by `resume_cron_workflow` |
| `resume_cron_workflow` | Bounded, reversible | Resumes a cron workflow's schedule; undone by `suspend_cron_workflow` |
| `sync_application` | Costly, irreversible | Syncs an application to the target revision it is configured with, without pruning; refused while an operation runs |
| `refresh_application` | Bounded, self-healing | Asks Argo CD to compare an application with Git again; nothing in the cluster changes |

Writes act only on what the `tools` settings name, and none are allowed when they are empty:

```yaml
tools:
  workflow_templates: ["data/nightly-etl", "slack-notify"]
  workflow_namespaces: ["data"]
  cron_workflows: ["data/nightly-etl-cron"]
  applications: ["orders", "argocd/payments"]
```

A cluster workflow template is named without a namespace. Reads stay in the configured `namespaces` and `projects` when those are set.

Each write is planned first, and runs only while its target still looks as it did in the plan. A workflow the plugin submits carries the label `marmotdata.io/task-run`. Argo has nowhere to record who asked for a change, so the task run and the person behind each write are written to the plugin's log.

## Triggers

| Trigger | Fires |
|---|---|
| `workflow_failed` | Once for each workflow started from a watched template that ends Failed or Error. `templates` limits it to some templates; the workflow's message is untrusted detail |
| `application_unhealthy` | Once when an application's health turns Degraded or its sync status turns OutOfSync, and again after it recovers and fails again |

Both poll every five minutes by default.

## Limits

A rate-limited or failing read is retried up to four times, honouring `Retry-After` up to a minute. Redirects are not followed, so the token never leaves the configured server.
