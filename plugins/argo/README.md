The Argo plugin reads the REST APIs of Argo Workflows and Argo CD; either can be left out. From Argo Workflows it catalogues workflow templates, cluster workflow templates and cron workflows, and from Argo CD applications and projects. Sync status, health, last runs and other values that change between runs stay out of the catalog; the read tools return them.

Templates are linked to the templates, cron workflows and workflow templates that reference them through `templateRef` or `workflowTemplateRef`, and to the cron workflows and parent templates that started them in recent workflows. Only those links are kept from workflows, and only between objects catalogued in the same run. Each project contains its applications, a GitHub or GitLab repository feeds each application that reads it, and an application deploys the Kubernetes namespace it targets and the namespaces, Deployments, StatefulSets, Services and CronJobs it manages.

## Before you start

Argo Workflows takes a bearer token, usually a Kubernetes service account token when the server runs with `--auth-mode=client`; a server running with `--auth-mode=server` needs none. The token needs to list workflow templates, cron workflows and workflows in the namespaces to read, and cluster workflow templates unless you turn them off.

Argo CD takes an API token: generate one for a local account with the `apiKey` capability, or for a project role. Discovery and the read tools need `get` on applications and projects; the write tools need `sync` and `get` on the applications they act on.

Both servers can sit behind a path prefix, such as `https://tools.example.com/argo-cd`.

## Naming

Workflow templates, cron workflows and applications are named `<namespace>.<name>`, for example `mrn://asset/application/argo-cd/argocd.orders`; cluster workflow templates and projects by name alone.

Kubernetes objects and repositories get the names their own plugins give them, so the lineage joins what those plugins catalogue. A Kubernetes object is `<namespace>-<name>`, prefixed with the cluster name when the Kubernetes pipeline sets `cluster_name`; set the same value in `cluster_names` here. github.com and gitlab.com are recognised; for GitHub Enterprise Server or a self-managed GitLab, name the host in `git_providers`. Repositories on other hosts and Helm or OCI chart sources get no lineage.

A destination cluster without an entry in `cluster_zones` carries its API server's host and port, and Marmot picks the zone of the Kubernetes pipeline that connected to that address.

## Limits

A read that fails for any list fails the run, so a denied read never empties what the catalog holds. Redirects are not followed, so a token never leaves the configured server. A workflow the plugin submits carries the label `marmotdata.io/task-run`, and because Argo has nowhere to record who asked for a change, the task run, chat turn or MCP call and the person behind each write are written to the plugin's log.
