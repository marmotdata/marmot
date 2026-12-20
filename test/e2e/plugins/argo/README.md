# argo

The fake is WireMock, serving the mappings in `fixture/mappings` with bodies from `fixture/__files`. Argo Workflows
answers at the root and Argo CD under `/argo-cd`, which also covers a server behind a path prefix. Real servers need a
Kubernetes cluster running both controllers, which is far heavier than the suite allows for one plugin.

Each mapping matches the server's bearer token (`argo_e2e_workflows_token` or `argo_e2e_argocd_token`), the path
and the query the plugin must send. Anything else gets the catch-all 599, which the test fails on.

| Endpoint | Fixture |
|---|---|
| `GET /api/v1/workflow-templates/data` | `child-report`, `extract-orders` and `nightly-etl`, whose DAG references `extract-orders` and the cluster template `slack-notify` |
| `GET /api/v1/cluster-workflow-templates` | `slack-notify` |
| `GET /api/v1/cron-workflows/data` | `hourly-report` (older single `schedule`, suspended, inline steps referencing `child-report`) and `nightly-etl-cron` (`schedules`, `workflowTemplateRef` to `nightly-etl`) |
| `GET /api/v1/workflows/data?listOptions.labelSelector=workflows.argoproj.io/workflow-template` | a `nightly-etl-cron` run, and a `child-report` workflow owned by it |
| `GET /api/v1/workflows/data?listOptions.labelSelector=workflows.argoproj.io/cluster-workflow-template` | one `slack-notify` workflow |
| `GET /argo-cd/api/v1/applications` | `monitoring` (internal Git host, cluster by IP), `shop-api` (GitHub, automated sync) and `shop-worker` (GitLab and a Helm chart, destination by name) |
| `GET /argo-cd/api/v1/projects` | `default` and `shop` |

`fixture/remove` drops `hourly-report` from the cron workflow list. `fixture/break` renames the entrypoint of
`nightly-etl`.

Sources: the Argo Workflows swagger at tag v4.1.8 (`api/openapi-spec/swagger.json`: `WorkflowTemplateList`,
`ClusterWorkflowTemplateList`, `CronWorkflowList`, `WorkflowList`, `listOptions.*` query parameters) and the Argo CD
swagger at tag v3.6.7 (`assets/swagger.json`: `v1alpha1ApplicationList`, `v1alpha1AppProjectList`,
`applicationv1alpha1ResourceStatus`, `v1alpha1RevisionHistory`). Check these when updating the fake.
