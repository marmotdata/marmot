The Grafana plugin catalogues dashboards, their panels (as charts) and the configured data sources. Each dashboard CONTAINS its charts and each data source FEEDS the charts that use it. Panels querying a PostgreSQL, MySQL, SQL Server or ClickHouse data source are linked to the tables they read, named the way that database's own Marmot plugin names them, so the edges land on its assets; template variables and Grafana macros never produce an edge. Data source credentials are never read.

It also offers read tools, so a task diagnosing an alert can query the metrics, logs and alerts behind it through the data sources Grafana already has.

## Required permissions

Create a service account under **Administration > Service accounts** with the **Viewer** role, and add a token to it (`glsa_...`). Viewer reads dashboards, library panels and the data source list. If the token cannot list data sources, the run still completes, but no DataSource assets are created and the tools cannot find their data sources.

The tools use the same token. A Viewer may query every data source by default; if your Grafana restricts data source permissions, grant the service account **Query** on the data sources the tools should reach.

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

`role_attribute_path` is written that way because `grafana.ini` strips the quotes from a literal `'Viewer'` and reads it as a claim name. If Grafana cannot reach the key set URL, save the key set to a file, set `jwk_set_file`, and refresh it when Marmot rotates its keys. Each pipeline signs in as its own Grafana user named by its subject, so renaming the pipeline makes a new user. A user signed in by JWT has its own permissions, not a service account's: grant it data source Query where needed.

## Sign in with a token file

On a runner (`marmot ingest`) with an identity of its own, such as a Kubernetes service account, set `token_file` instead of `api_key`. The file is read on every request, so a projected service account token rotated in place is picked up at once. Mount the token with an audience of its own, such as `grafana`, and configure `[auth.jwt]` as in [Sign in with Marmot's identity](#sign-in-with-marmots-identity), but with the cluster's keys (`jwk_set_file`, or `jwk_set_url` pointing at the API server's `/openid/v1/jwks`) and `expect_claims` naming the cluster's issuer exactly (`kubectl get --raw /.well-known/openid-configuration`), the service account (`system:serviceaccount:<namespace>:<name>`) and that audience.

## Tools

The tools only read, so they need no approval, but a runner's policy must still name each one. Every query goes through Grafana's data source proxy and Alertmanager API, which add each data source's credentials, TLS settings and headers, so the runner holds one Grafana token rather than one per backend. Set a Mimir or Loki tenant (`X-Scope-OrgID`) as a custom HTTP header on the data source in Grafana.

- `list_datasources`: the Prometheus-compatible, Loki and Alertmanager data sources the tools may query.
- `query_metrics`: a PromQL instant or range query against a Prometheus, Mimir or Thanos data source.
- `query_logs`: the newest lines a LogQL query matches on a Loki data source.
- `list_alerts`: the alerts firing now, from Grafana's own Alertmanager, an Alertmanager data source, or a Prometheus data source's rules.

`tools.datasources` limits which data sources they reach, and the other `tools` settings cap ranges, series, points and log lines. Label values, log lines and annotations come from whatever exports the metrics or writes the rules, so every result is marked untrusted. Log lines and annotations are redacted for common credential shapes, which is a safeguard, not a guarantee.

The tools send the token and bring back logs, so they need `https` unless `host` is `localhost`, a loopback address or a Kubernetes service name (`*.svc` or `*.svc.cluster.local`).
