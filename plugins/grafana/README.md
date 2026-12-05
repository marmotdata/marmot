The Grafana plugin discovers dashboards, their panels and the configured data sources from a Grafana instance. Panels backed by a SQL data source are linked to the tables their queries read.

It also offers four read tools, so a task diagnosing an alert can find the data sources and query the metrics, logs and alerts behind it through the data sources Grafana already has. See [Tools](#tools).

## Assets

| Asset | Name | Notes |
|-------|------|-------|
| Dashboard | `<folder>/<title>`, or `<title>` in the General folder | Description, tags, version, time range and refresh interval from Grafana |
| Chart | `<dashboard name>/<panel title>` | One per panel; untitled panels are `panel-<id>`. Rows are flattened, text panels skipped. SQL, PromQL and LogQL queries are recorded on the chart |
| DataSource | The data source name | Type, address and database. Credentials are never read |

## Lineage

- Dashboard CONTAINS Chart
- DataSource FEEDS Chart, for every data source a panel or one of its queries uses
- Table FEEDS Chart and Table FEEDS Dashboard, for panels querying a PostgreSQL, MySQL, SQL Server or ClickHouse data source. Tables are named the way the native Marmot plugin for that database names them, so the edges land on assets discovered by those plugins. Template variables and Grafana macros in a query never produce an edge.

## Authentication

Create a service account in Grafana (Administration, Service accounts) and add a token to it. Tokens start with `glsa_`.

The Viewer role is enough: it reads dashboards, library panels and the data source list (names and addresses, never credentials). Should a token not be allowed to list data sources, the run still completes; charts then record the data source type and uid from the dashboard and no DataSource assets are created.

The tools need the same token. A Viewer may query every data source by default, read Grafana's own alerts and read an Alertmanager data source's alerts. If your Grafana restricts data source permissions, grant the service account Query on the data sources the tools should reach.

### Sign in with Marmot's identity (Grafana JWT authentication)

In Marmot, choose "Marmot's identity" when adding the source. It works wherever Marmot has a workload identity issuer (Docker, a VM, Kubernetes or Marmot Cloud) and leaves no Grafana secret anywhere: before every run, connection test, query and tool call Marmot mints a 5-minute token for the pipeline (subject `pipeline:<pipeline-name>`, or `pipeline-id:<id>` where Marmot names pipelines by id), which the plugin sends as `Authorization: Bearer <token>`. Its audience is the origin of `host` (scheme, host and port), derived by Marmot and the plugin whatever the config's `audience` says, so a token is only good for the Grafana it was sent to. Grafana verifies it against Marmot's published keys:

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

Marmot shows this block, with its real issuer, audience and subject, under the tile. Grafana must reach the key set URL; where it cannot, save the key set to a file and set `jwk_set_file`, and refresh the file when Marmot rotates its keys. Each pipeline signs in as its own Grafana user, named by its subject, so with name subjects renaming the pipeline makes a new user.

The plugin needs a token from its host for this: run outside Marmot (`marmot ingest`), a config with `audience` is refused.

### Sign in with a token file

This is for a runner (`marmot ingest`) that presents an identity of its own, such as its Kubernetes service account. A Marmot server reads only the files an admin allowed (`plugins.allowed_file_paths`).

Instead of `api_key`, set `token_file` to a file holding a bearer token. The plugin reads it on every request and sends it as `Authorization: Bearer <token>`, so a file that is rotated in place, such as a projected Kubernetes service account token, is picked up at once. Set one of `api_key`, `token_file` and `audience`. The file must hold one line; it is never logged or quoted in an error.

With a projected service account token, Grafana validates it as a JWT against the cluster's signing keys, so no Grafana secret exists anywhere. Mount the token with an audience of its own:

```yaml
volumes:
  - name: grafana-token
    projected:
      sources:
        - serviceAccountToken:
            audience: grafana
            expirationSeconds: 3600
            path: token
```

and set `token_file: /var/run/secrets/grafana/token` (wherever it is mounted). Then turn on JWT authentication in Grafana (`grafana.ini`, or the `GF_AUTH_JWT_*` environment variables). These keys are from Grafana's [JWT authentication docs](https://grafana.com/docs/grafana/latest/setup-grafana/configure-access/configure-authentication/jwt/) and its `authn` JWT client:

```ini
[auth.jwt]
enabled = true
# Grafana strips a "Bearer " prefix from this header. Service account
# tokens (glsa_) still work on the same header: a value that is not a JWT
# with a sub claim falls through to them.
header_name = Authorization
# sub is system:serviceaccount:<namespace>:<name>.
username_claim = sub
auto_sign_up = true
# Either the cluster's JWKS published to Grafana as a file ...
jwk_set_file = /etc/grafana/jwks/jwks.json
# ... or fetched from the API server (needs a CA and, unless anonymous
# discovery is allowed, a token of its own):
# jwk_set_url = https://kubernetes.default.svc/openid/v1/jwks
# tls_client_ca = /var/run/secrets/kubernetes.io/serviceaccount/ca.crt
# jwk_set_bearer_token_file = /var/run/secrets/kubernetes.io/serviceaccount/token
# Accept only this service account, for this audience, from this cluster.
expect_claims = {"iss": "https://kubernetes.default.svc.cluster.local", "sub": "system:serviceaccount:marmot:marmot-runner", "aud": ["grafana"]}
# Every user signed in this way is a Viewer. Not the literal 'Viewer': grafana.ini strips
# the outer quotes and reads Viewer as a claim name.
role_attribute_path = join('', ['Viewer'])
role_attribute_strict = true
```

Notes:

- `iss` must equal the cluster's service account issuer exactly (`kubectl get --raw /.well-known/openid-configuration`). `iss` and `sub` must be strings; `aud` may be a string or a list. Any other key in `expect_claims` must match the claim exactly.
- Without `role_attribute_path`, Grafana gives the user `auto_assign_org_role` (Viewer by default); `role_attribute_strict = true` with the expression above makes the role explicit and refuses sign-in if it ever evaluates to nothing.
- A user signed in by JWT has the user's permissions, not a service account's: grant data source Query to that user (or a team it is in) if your Grafana restricts data sources.
- The JWKS is cached for `cache_ttl` (60m by default) when fetched from `jwk_set_url`. A `jwk_set_file` must be refreshed when the cluster's signing key rotates.

## Configuration

```yaml
host: "https://grafana.company.com"
api_key: "${GRAFANA_TOKEN}"
include_panels: true
include_datasources: true
discover_lineage: true
page_size: 100
verify_ssl: true
# Or, instead of api_key, a token read from a file on every request:
# token_file: /var/run/secrets/grafana/token
# PEM certificate of a private CA that signed Grafana's certificate.
# ca_certificate: |
#   -----BEGIN CERTIFICATE-----
#   ...
```

## Naming

Table MRNs follow the owning plugin's naming, for example `mrn://asset/table/postgresql/shop.public.orders` for PostgreSQL, and carry the data source's host and port as a hint so Marmot picks the zone that owns that server. Set `zone` when you catalogue more than one Grafana; it becomes part of the MRN of every Grafana asset.

## Tools

The tools only read. They need no plan and no approval, but a runner's policy must still name each one. Every query goes through Grafana: Prometheus and Loki through its data source proxy (`/api/datasources/proxy/uid/<uid>/...`), alerts through its Alertmanager API (`/api/alertmanager/<uid>/api/v2/alerts`). Grafana adds the credentials, TLS settings and custom headers configured on each data source, so the runner holds one Grafana token rather than one per backend.

| Tool | Returns |
| --- | --- |
| `list_datasources` | The Prometheus-compatible, Loki and Alertmanager data sources the tools may query, with uid, name, type, whether each is Grafana's default and which tools read it, so a task picks a data source rather than guessing. `type` narrows it to one type |
| `query_metrics` | A PromQL instant query, or a range query when `range_minutes` is set, against a Prometheus-type data source (Prometheus, Mimir, Thanos). Series sorted by labels, with the values exactly as Prometheus writes them |
| `query_logs` | The newest lines a LogQL query matches on a Loki data source, newest first across streams, with credentials redacted and each line capped at 2 KiB. A metric query, such as `count_over_time`, returns series like `query_metrics` |
| `list_alerts` | The alerts firing now, with labels and annotations: from Grafana's own Alertmanager (`grafana`, the default), an Alertmanager data source, Mimir's included, or a Prometheus data source's rules. `label_name` and `label_value` narrow it to alerts sharing a label, such as the namespace of the alert that started the task |

A runner serves them once its policy names them:

```yaml
sources:
  grafana:
    query: false
    tools:
      list_datasources: {}
      query_metrics: {}
      query_logs: {}
      list_alerts: {}
```

Data sources are named by uid or name and looked up in Grafana's data source listing, so the token must be able to list them. A data source of the wrong type for the tool is refused.

Label values, log lines and annotations are written by whatever exports the metrics, runs the workload or writes the rule, so every result is marked untrusted. Log lines and annotations are redacted for bearer tokens, `Authorization` headers, AWS access key ids and secret keys, private key blocks, `password`, `secret`, `token` and `api_key` values and anything shaped like a JWT, the same as the Kubernetes plugin's `pod_logs`. It is a safeguard, not a guarantee. Control characters are stripped from everything returned.

### Limits

```yaml
tools:
  datasources:
    - "prometheus"
    - "loki"
    - "grafana"
  alert_source: "grafana"
  max_range_hours: 24
  max_series: 20
  max_points: 300
  min_step_seconds: 15
  max_log_lines: 100
  timeout_seconds: 30
```

| Setting | Default | Range | Effect |
| --- | --- | --- | --- |
| `datasources` | every data source | | Data sources, by uid or name, the tools may query. `grafana` stands for Grafana's own Alertmanager. Empty allows every Prometheus, Loki and Alertmanager data source the token can query |
| `alert_source` | `grafana` | | What `list_alerts` reads when the task names no source |
| `max_range_hours` | 24 | 1 to 168 | Longest range one query may cover. A longer one is refused |
| `max_series` | 20 | 1 to 200 | Most series returned. Extra ones are dropped and the result says `truncated` |
| `max_points` | 300 | 10 to 11000 | Most points per series. The step is raised to keep under it |
| `min_step_seconds` | 15 | 1 to 3600 | Smallest step of a range query |
| `max_log_lines` | 100 | 1 to 500 | Most log lines returned, and the default `limit` |
| `timeout_seconds` | 30 | 1 to 120 | How long one call may take. `query_metrics` also passes it to Prometheus as the query timeout |

Whatever the settings, a response over 16 MiB is refused rather than read, and a result is kept under the 256 KiB a read may return: series, lines and alerts beyond about 192 KiB are dropped and the result says `truncated`. Each label value is capped at 256 bytes and each annotation at 1 KiB. Queries end now unless `end_minutes_ago` (up to 30 days) moves them back.

### Tenants

Grafana's data source proxy sends the custom headers set on the data source, so a Mimir or Loki tenant (`X-Scope-OrgID`) is configured there, under HTTP headers, not in this plugin. Mimir and Loki with multi-tenancy turned off need none: they use the tenants `anonymous` and `fake`. Provisioned, the data sources the tools read look like this:

```yaml
apiVersion: 1
datasources:
  - name: Mimir
    uid: mimir
    type: prometheus
    url: http://mimir-gateway.observability.svc.cluster.local/prometheus
    jsonData:
      prometheusType: Mimir
      httpHeaderName1: X-Scope-OrgID
    secureJsonData:
      httpHeaderValue1: team-a
  - name: Loki
    uid: loki
    type: loki
    url: http://loki-gateway.observability.svc.cluster.local
    jsonData:
      httpHeaderName1: X-Scope-OrgID
    secureJsonData:
      httpHeaderValue1: team-a
  - name: Alertmanager
    uid: alertmanager
    type: alertmanager
    url: http://mimir-gateway.observability.svc.cluster.local
    jsonData:
      implementation: mimir
```

A plain Prometheus needs only `type: prometheus` and its URL. `list_alerts` with `source: mimir` reads the Mimir ruler's alerts; with `source: alertmanager`, the Alertmanager's, silences applied.

### Plain http

The tools send the token, and bring logs back, so they use `https` unless `host` is `localhost`, a loopback address or a Kubernetes service name (`*.svc` or `*.svc.cluster.local`), whose traffic stays in the cluster. Discovery accepts any host, as before.

