The Grafana plugin catalogues dashboards, their panels as charts, and the configured data sources. Each dashboard contains its charts and each data source feeds the charts that use it. Panels querying a PostgreSQL, MySQL, SQL Server or ClickHouse data source are linked to the tables they read, named the way that database's own Marmot plugin names them, so the edges land on its assets; template variables and Grafana macros never produce an edge. Data source credentials are never read.

Its read tools let a task diagnosing an alert query the metrics, logs and alerts behind it through the data sources Grafana already has. Every query goes through Grafana's data source proxy and Alertmanager API, so the runner holds one Grafana token rather than one per backend.

## Required permissions

Create a service account under **Administration > Service accounts** with the **Viewer** role, and add a token to it (`glsa_...`). Viewer reads dashboards, library panels and the data source list. If the token cannot list data sources, the run still completes, but no data source assets are created and the tools cannot find their data sources.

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

The tools send the token and bring back logs, so they need `https` unless the host is `localhost`, a loopback address or a Kubernetes service name (`*.svc` or `*.svc.cluster.local`). Log lines and annotations are redacted for common credential shapes, which is a safeguard, not a guarantee.
