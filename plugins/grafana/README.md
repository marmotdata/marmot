The Grafana plugin catalogues dashboards, their panels as charts, Grafana-managed alert rules and the configured data sources. Each dashboard contains its charts and each data source feeds the charts that use it. Panels and alert rules querying a PostgreSQL, MySQL, SQL Server, ClickHouse, BigQuery or Snowflake data source are linked to the tables their SQL reads, and those on an Elasticsearch or OpenSearch data source set to a single index to that index, named the way that technology's own Marmot plugin names them, so the edges land on its assets; template variables and Grafana macros never produce an edge. A query that names no table, such as PromQL or LogQL, links the dashboard or rule to its data source instead. Query text and data source credentials are never recorded.

Its read tools let a task diagnosing an alert query the metrics, logs and alerts behind it through the data sources Grafana already has. Every query goes through Grafana's data source proxy and Alertmanager API, so the pipeline holds one Grafana token rather than one per backend. Its alerting tools and trigger act only on the folders listed under **Folders** in the pipeline's **Tools** settings (`tools.folders`), which is empty unless you set it.

When another plugin catalogs the server a data source reads from, such as a Kubernetes Service, Marmot links the two by the data source's address. An address that only means something inside a cluster is linked when the pipeline reached Grafana by the name of a Service there, such as `http://grafana.monitoring.svc:3000`. Otherwise the data source's page asks people who manage pipelines which cluster Grafana is in. Data sources in browser mode are not linked.

A dashboard or alert rule is linked to the Kubernetes namespaces, Deployments, StatefulSets and CronJobs that its Prometheus and Loki queries name, such as `{namespace="media", deployment="jellyfin"}`. A rule's own labels count too when all its queries ask one data source. Marmot looks in the cluster that serves the data source, so that server has to be cataloged there. An alert that fires is then shown on what its rule watches. A dashboard that a run can't read keeps its links until a run reads it. No link is made from:

- a variable, a regular expression or a negative matcher
- a workload without its namespace, or a pod, service or job
- a query that uses `unless`, or that writes a namespace, cluster or workload label with `label_replace`
- a query that is switched off or a rule that is paused
- a query whose cluster is a pattern or a variable, unless that variable has only one value
- a query that names no cluster, where anything else in Grafana asks the same data source for one by its fixed name, such as `cluster="prod"`. That data source then counts as holding several clusters, and only a query with the exact name of its cluster is linked
- a data source that is a variable, is in browser mode or shares its server with another tenant (`X-Scope-OrgID`)

## Required permissions

Create a service account under **Administration > Service accounts** with the **Viewer** role, and add a token to it (`glsa_...`). Viewer reads dashboards, library panels, alert rules and the data source list. A pipeline whose tools silence alerts or annotate dashboards needs a token of an **Editor** service account instead, since a Viewer may do neither. If the token cannot list data sources, the run still completes, but no data source assets are created and the tools cannot find their data sources. A token that cannot read alert rules fails the run, so that no rule reads as removed; leave alert rules out of discovery if Grafana restricts them.

A Viewer may query every data source by default; if your Grafana restricts data source permissions, grant the service account **Query** on the data sources the tools should reach. Set a Mimir or Loki tenant (`X-Scope-OrgID`) as a custom HTTP header on the data source in Grafana.

## Sign in with Marmot's identity

Choose **Marmot's identity** when adding the source to leave no Grafana secret anywhere. Marmot mints a 5-minute token for each run, connection test, query and tool call, with the Grafana origin as its audience, and Grafana verifies it against Marmot's published keys. Turn on JWT authentication in Grafana; the form shows this block with your real values:

```ini
[auth.jwt]
enabled = true
header_name = Authorization
username_claim = sub
auto_sign_up = true
jwk_set_url = https://<marmot-host>/.well-known/jwks.json
expect_claims = {"iss": "https://<marmot-host>", "aud": ["https://<grafana-host>"], "sub": "pipeline:<pipeline-name>"}
role_attribute_path = join('', ['Viewer'])
role_attribute_strict = true
```

`role_attribute_path` is written that way because `grafana.ini` strips the quotes from a literal `'Viewer'` and reads it as a claim name. If Grafana cannot reach the key set URL, save the key set to a file, set `jwk_set_file`, and refresh it when Marmot rotates its keys. Each pipeline signs in as its own Grafana user named by its subject, so renaming the pipeline makes a new user, and that user needs data source Query where it is restricted.

A runner with an identity of its own, such as a Kubernetes service account, can use a token file instead. Mount the token with an audience of its own, such as `grafana`, and configure `[auth.jwt]` as for Marmot's identity, but with the cluster's keys (`jwk_set_file`, or `jwk_set_url` pointing at the API server's `/openid/v1/jwks`) and `expect_claims` naming the cluster's issuer exactly (`kubectl get --raw /.well-known/openid-configuration`), the service account (`system:serviceaccount:<namespace>:<name>`) and that audience.

## Limits

The alert trigger needs a stored service account token, because a token of Marmot's identity lasts 5 minutes. The tools that silence alerts or annotate dashboards work with Marmot's identity once `role_attribute_path` gives `Editor` instead of `Viewer`.

The tools send the token and bring back logs, so they need `https` unless the host is `localhost`, a loopback address or a Kubernetes service name (`*.svc` or `*.svc.cluster.local`). Log lines and annotations are redacted for common credential shapes, which is a safeguard, not a guarantee.
