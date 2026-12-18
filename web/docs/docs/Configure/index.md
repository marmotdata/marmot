---
title: Configuration reference
description: Every setting for a self-hosted Marmot server, its environment variable and its default.
---

# Configuration reference

Configure a self-hosted Marmot with a YAML file or environment variables. Every setting is optional apart from the database, and each table lists its default.

## Configuration file

By default, Marmot looks for `config.yaml` in the current directory. Use the `--config` flag to specify a different path.

```yaml
database:
  host: localhost
  port: 5432
  user: postgres
  password: <database-password>
  name: marmot
server:
  host: 0.0.0.0
  port: 8080
logging:
  level: info
  format: json
```

## Environment variables

All configuration options can be set via environment variables using the `MARMOT_` prefix with underscores separating nested keys. For example, `database.host` becomes `MARMOT_DATABASE_HOST`. List values can be given as comma-separated environment variables.

## Server

| Key                              | Description                                                                        | Default   |
| -------------------------------- | ---------------------------------------------------------------------------------- | --------- |
| `server.host`                    | Bind address                                                                        | `0.0.0.0` |
| `server.port`                    | HTTP port                                                                           | `8080`    |
| `server.root_url`                | Public URL of this Marmot instance                                                  | -         |
| `server.custom_response_headers` | Extra HTTP headers added to every response (config file only)                       | -         |
| `server.encryption_key`          | Key used to encrypt stored credentials at rest, generate one with `marmot generate-encryption-key` | -         |
| `server.allow_unencrypted`       | Allow running without an encryption key, storing credentials unencrypted            | `false`   |
| `server.tls.cert_path`           | Path to server TLS certificate                                                      | -         |
| `server.tls.key_path`            | Path to server TLS private key                                                      | -         |
| `server.tls.ca_cert_path`        | Path to CA cert for client verification (mTLS)                                      | -         |
| `server.max_request_body_bytes`  | Largest request body Marmot accepts, in bytes                                       | `10485760` (10 MiB) |
| `server.max_ingest_body_bytes`   | Largest request body for an ingestion run's batch (`POST /api/v1/runs/assets/batch`), in bytes | `268435456` (256 MiB) |
| `server.request_body_timeout`    | Seconds a request body may take to arrive                                           | `60`      |
| `server.ingest_body_timeout`     | Seconds an ingestion run's batch may take to arrive                                 | `600`     |

Marmot answers a request whose body is over its limit with `413 Request Entity Too Large` before reading the rest of it. An ingestion run sends every asset it discovered in one request, so its batch has the larger `server.max_ingest_body_bytes`. Raise that if a run with a large catalog is refused, and keep any reverse proxy in front of Marmot at least as generous on that path. Setting either to `0` uses its default, and there is no setting that removes the limit.

A request whose body has not fully arrived within `server.request_body_timeout` seconds, or `server.ingest_body_timeout` for an ingestion run's batch, is answered with `408 Request Timeout`. The time runs from when Marmot has the request's headers until the handler has read the whole body, so a request that takes long to process is not cut off once its body has been read. If runs from a slow network are refused, raise `server.ingest_body_timeout`. Setting either to `0` uses its default, and there is no setting that turns the timeout off.

See [TLS](./tls.md) to set up TLS and the [Helm deployment guide](../Deploy/Helm.md#encryption-key) for managing the encryption key in Kubernetes.

### Session signing key

Marmot signs the tokens behind sign-in sessions, `marmot login` and OAuth apps with a key it generates on first start and keeps in the database. With `server.encryption_key` set, that key is stored encrypted. A key stored unencrypted by an earlier release is encrypted the first time the new release starts, keeping the same key, so nobody is signed out. Without an encryption key the signing key stays unencrypted and Marmot logs a warning at startup, because anyone who can read the database, including a backup, could sign tokens for any user.

If `server.encryption_key` changes or is lost, Marmot can't read the stored signing key. It never replaces the key on its own, so a replica with the wrong encryption key can't sign everyone out: Marmot won't start and logs an error about the JWT signing key. Either put the previous encryption key back, or delete the stored key and restart, after which Marmot generates a new one and everyone signs in again:

```sql
DELETE FROM system_secrets WHERE key = 'jwt_signing_key';
```

API keys keep working either way. Pipeline credentials stored with the previous encryption key can't be read with a new one either, so enter them again.

A release from before signing keys were encrypted uses the encrypted value as its key, so after a downgrade everyone signs in again, and again after upgrading back. The same applies to upgrading: once the first replica on the new release starts, replicas still on the earlier release reject every existing session, and sessions they start are rejected by the new release. Upgrade all replicas together rather than one at a time: stop every replica on the earlier release before the first one on the new release starts.

Set `server.root_url` to the address people use, such as `https://marmot.example.com`, before you turn on single sign-on or use `marmot login`. Marmot builds its sign-in callback URLs from it:

```yaml
server:
  root_url: https://marmot.example.com
```

## Database

Marmot needs PostgreSQL 14 or later, and a database user that can create tables and indexes.

| Key                      | Description                              | Default     |
| ------------------------ | ---------------------------------------- | ----------- |
| `database.host`          | PostgreSQL host                          | `localhost` |
| `database.port`          | PostgreSQL port                          | `5432`      |
| `database.user`          | Database username                        | `postgres`  |
| `database.password`      | Database password                        | `postgres`  |
| `database.name`          | Database name                            | `marmot`    |
| `database.sslmode`       | SSL mode (disable, require, verify-full) | `disable`   |
| `database.max_conns`     | Maximum open connections                 | `50`        |
| `database.idle_conns`    | Minimum idle connections                 | `25`        |
| `database.conn_lifetime` | Connection lifetime in minutes           | `5`         |

## Logging

Set the format to `console` for readable output while you develop.

| Key              | Description                                                | Default |
| ---------------- | ---------------------------------------------------------- | ------- |
| `logging.level`  | Log level (trace, debug, info, warn, error, fatal, panic)  | `info`  |
| `logging.format` | Output format (json, console)                              | `json`  |

## Authentication

| Key                                | Description                                                                 | Default |
| ---------------------------------- | --------------------------------------------------------------------------- | ------- |
| `auth.anonymous.enabled`           | Allow browsing without logging in                                            | `false` |
| `auth.anonymous.role`              | Role assigned to anonymous users                                             | `user`  |
| `auth.dcr.allowed_redirect_hosts`  | Hosts allowed in https redirect URIs for dynamically registered OAuth clients; empty keeps registration loopback-only | -       |

See [anonymous access](./anonymous-access.md) for anonymous browsing and [allow a hosted client](../MCP/connect-a-client.md#allow-a-hosted-client) for allowing hosted MCP clients such as claude.ai to sign in with OAuth.

### Single sign-on providers

Single sign-on providers are configured under `auth.<provider>`, where `<provider>` is one of `google`, `github`, `gitlab`, `keycloak`, `okta`, `slack` or `auth0`, or `generic_oidc` for any other OIDC-compliant provider. The common keys are:

| Key                              | Description                                        | Default            |
| -------------------------------- | -------------------------------------------------- | ------------------ |
| `auth.<provider>.enabled`        | Enable this provider                               | `false`            |
| `auth.<provider>.client_id`      | OAuth client ID                                    | -                  |
| `auth.<provider>.client_secret`  | OAuth client secret                                | -                  |
| `auth.<provider>.url`            | Provider URL, where applicable                     | provider-specific  |
| `auth.<provider>.redirect_url`   | OAuth callback URL for this Marmot instance        | -                  |
| `auth.<provider>.scopes`         | OAuth scopes to request                            | provider-specific  |
| `auth.<provider>.allow_signup`   | Create Marmot users on first sign-in               | `true`             |
| `auth.<provider>.team_sync`      | Synchronise team membership from provider groups   | disabled           |
| `auth.<provider>.group_mapping`  | Map provider groups to Marmot roles                | -                  |

Each provider has its own options and setup steps. See [single sign-on](./Authentication/index.md) for each provider's guide.

## Search

| Key              | Description                     | Default |
| ---------------- | ------------------------------- | ------- |
| `search.timeout` | Search query timeout in seconds | `10`    |

The optional Elasticsearch backend is configured under `search.elasticsearch`. See [search backend](./elasticsearch.md) for its options.

## Metrics

| Key                                     | Description                                                       | Default                          |
| --------------------------------------- | ------------------------------------------------------------------ | -------------------------------- |
| `metrics.enabled`                       | Serve Prometheus metrics on a separate port at `/metrics`          | `false`                          |
| `metrics.port`                          | Port for the metrics server                                        | `9090`                           |
| `metrics.pprof.enabled`                 | Serve Go pprof profiles at `/debug/pprof/` on the metrics port      | `false`                          |
| `metrics.pprof.mutex_profile_fraction`  | Sample one in this many mutex contention events while pprof is on   | `10`                             |
| `metrics.pprof.block_profile_rate`      | Sample one blocking event per this many nanoseconds while pprof is on | `10000`                        |
| `metrics.schemas.excluded_asset_types`  | Asset types excluded from schema coverage metrics                   | `Service`                        |
| `metrics.schemas.excluded_providers`    | Providers excluded from schema coverage metrics                     | -                                |

## Pipelines

| Key                            | Description                                                | Default |
| ------------------------------ | ----------------------------------------------------------- | ------- |
| `pipelines.max_workers`        | Maximum concurrent pipeline runs processed by this instance | `10`    |
| `pipelines.scheduler_interval` | Seconds between scheduler checks for due pipeline runs      | `60`    |
| `pipelines.lease_expiry`       | Seconds before an abandoned run lease is reclaimed          | `300`   |
| `pipelines.claim_expiry`       | Seconds before an unstarted run claim expires               | `30`    |

## Kubernetes operator

| Key                        | Description                                              | Default         |
| -------------------------- | --------------------------------------------------------- | --------------- |
| `operator.enabled`         | Synchronise scheduled pipelines with the Marmot operator  | `false`         |
| `operator.namespace`       | Namespace the operator manages pipeline resources in      | -               |
| `operator.service_account` | Service account used for pipeline resources               | `marmot-ingest` |

## Data queries

| Key                                     | Description                                                                 | Default |
| --------------------------------------- | --------------------------------------------------------------------------- | ------- |
| `query.enabled`                         | Let people and agents query sources set up to answer queries               | `true`  |
| `query.query_timeout`                   | Seconds before a query is cancelled                                         | `60`    |
| `query.max_rows_default`                | Rows returned when a query doesn't ask for a limit                          | `1000`  |
| `query.max_rows_cap`                    | Most rows any query can return                                              | `10000` |
| `query.instance_idle_ttl`               | Seconds an unused plugin process stays alive between queries                | `300`   |
| `query.ingest_on_query_source_interval` | Minimum seconds between query-triggered refreshes of one source             | `3600`  |
| `query.ingest_on_query_global_interval` | Minimum seconds between any two query-triggered refreshes                   | `60`    |

## Serving plugins

| Key                           | Description                                                                         | Default |
| ----------------------------- | ----------------------------------------------------------------------------------- | ------- |
| `query.serve.enabled`         | Accept plugins that serve queries from outside Marmot                                | `false` |
| `query.serve.listen_address`  | Address the serve listener binds                                                     | `:8443` |
| `query.serve.public_address`  | `host:port` serving plugins dial, when not the Marmot host on the listen port        | -       |
| `query.serve.replica_address` | Host, or `host:port`, other replicas forward queries to; only needed with several    | -       |
| `query.serve.ca_key_uri`      | KMS URI of the serving CA key (ECDSA P-256); stored in the database when unset        | -       |
| `query.serve.signing_key_uri` | KMS URI of the query signing key (ECDSA P-256)                                        | -       |

See [serve queries from your network](./serving-plugins.md).

## OpenLineage

| Key                        | Description                                         | Default |
| -------------------------- | ---------------------------------------------------- | ------- |
| `openlineage.auth.enabled` | Require authentication for the OpenLineage endpoint  | `true`  |

## Rate limiting

| Key                  | Description                        | Default |
| -------------------- | ----------------------------------- | ------- |
| `rate_limit.enabled` | Enable in-memory API rate limiting  | `false` |

Limits are counted per caller and per route. A signed-in member, service account or other credential is counted by its identity, and a request without credentials by its client IP address, so a new connection does not start a fresh allowance. A route counts once whatever its trailing slash or path parameters, so `/invites/<token>` is one route for every token. Behind a reverse proxy every request without credentials shares the proxy's address.

Signing in with a password and confirming your password for a sensitive action are limited to 10 attempts a minute per caller even when `rate_limit.enabled` is `false`.

## Banner

| Key                     | Description                              | Default    |
| ----------------------- | ----------------------------------------- | ---------- |
| `ui.banner.enabled`     | Show the banner                           | `false`    |
| `ui.banner.dismissible` | Allow users to dismiss the banner         | `true`     |
| `ui.banner.variant`     | Style (info, warning, error, success)     | `info`     |
| `ui.banner.message`     | Banner text                               | -          |
| `ui.banner.id`          | Identifier used to remember dismissals    | `banner-1` |

See [banner](./banner.md) for examples.

## Interface language

| Key                   | Description                                                             | Default |
| --------------------- | ----------------------------------------------------------------------- | ------- |
| `ui.default_language` | Language tag for visitors with no preference, empty detects the browser | -       |

See [Translations](../Develop/translations.md) for the available languages and how to contribute one.

## Telemetry

| Key                  | Description                          | Default                                    |
| -------------------- | ------------------------------------- | ------------------------------------------ |
| `telemetry.enabled`  | Send anonymous usage telemetry        | `true`                                     |
| `telemetry.endpoint` | Telemetry ingest endpoint             | `https://telemetry.marmotdata.io/v1/ingest` |
| `telemetry.interval` | Seconds between telemetry reports     | `86400`                                    |

See [Telemetry](./telemetry.md) for what is collected and how to opt out.

## Plugins

| Key                   | Description                                                          | Default |
| --------------------- | --------------------------------------------------------------------- | ------- |
| `plugins.registry`    | OCI registry namespace to install core plugins from, e.g. an internal mirror | -       |
| `plugins.autoinstall` | Pull missing core plugins from the registry at startup                | `true`  |
| `plugins.updates.enabled` | Check the signed plugin index for new plugin versions and advisories | `true` |
| `plugins.updates.auto_update` | Plugin updates Marmot applies by itself: `off`, `security` or `patch` | `security` |
| `plugins.updates.check_interval` | Seconds between plugin index checks | `43200` |
| `plugins.updates.index` | OCI reference or `https://` URL of the plugin index | `<registry>/index:latest` |
| `plugins.allowed_file_paths` | Files and directories on the server that a source's file settings, such as a token or certificate file, may name | - |

See [plugin updates](./plugin-updates.md) for how plugin versions are chosen and changed.

A plugin the server runs reads a file setting as the server, so a source may name only a path in `plugins.allowed_file_paths`. Any other path is refused when the source is saved and again before every run. Paths under `/var/run/secrets`, `/run/secrets`, `/proc` and `/etc` are refused even under a broader entry, unless the entry itself lies inside them. Mount the files plugins need and list them:

```yaml
plugins:
  allowed_file_paths:
    - /mnt/marmot/kubeconfigs
```

The CLI and plugins served from your own network are not checked: their files are their operator's business.

### Community plugins

Community plugins are published by people outside the Marmot project. An administrator reviews and approves each one at an exact version with `marmot plugins install <namespace/name>`, and Marmot runs it in a sandbox that allows only what it declared.

| Key | Description | Default |
| --- | --- | --- |
| `plugins.community.enabled` | Let administrators approve community plugins and pipelines run them. Marmot refuses them while the sandbox self-test fails on this machine | `false` |
| `plugins.community.registry_url` | Where the listing of community plugins is read from | `https://plugins.marmotdata.io` |
| `plugins.community.sandbox.minimum` | The weakest sandbox a community plugin may run in: `restricted` or `namespaces` | `restricted` |
| `plugins.community.sigstore.trusted_root` | A Sigstore trusted root file to check signatures against, in place of the one built into Marmot | - |
| `plugins.community.allowlist` | A file or `https://` URL listing the only plugins that may be approved, one `namespace/name@sha256:<digest>` per line | - |
| `plugins.community.allow_private_hosts` | Let a pipeline's owner allow a community plugin to reach a private, local or loopback endpoint or a Unix socket | `true` |
| `plugins.community.allowed_ports` | The only ports community plugins may connect to. Empty allows any port | - |
| `plugins.community.egress_proxy` | An `http://host:port` proxy that community plugins' connections go through | - |
| `plugins.community.limits.memory` | Memory for each plugin process, such as `512MiB` | built in |
| `plugins.community.limits.max_memory` | The most memory a pipeline may give a plugin process | built in |
| `plugins.community.limits.processes` | Processes each plugin may start | built in |
| `plugins.community.limits.max_processes` | The most processes a pipeline may let a plugin start | built in |
| `plugins.community.limits.cpus` | CPUs each plugin may use | built in |
| `plugins.community.limits.scratch` | Size of each plugin's scratch directory | built in |
| `plugins.community.limits.run_timeout` | Seconds one run of a community plugin may take | built in |
| `plugins.community.limits.min_interval` | Fewest seconds between scheduled runs of a community plugin's pipeline | built in |
| `plugins.community.limits.max_binary_bytes` | Largest plugin binary Marmot downloads for one platform, such as `1GiB` | `1GiB` |

The signed plugin index that [plugin updates](./plugin-updates.md) read can also withdraw a community plugin. When it blocks a version, or every plugin of a publisher, Marmot disables the plugin, stops its running processes and records the reason and any fixed version in the plugin's history. An administrator can then update it to a version that is not blocked. An advisory against a community plugin, or its removal from the registry, is recorded in the same history and changes nothing else. These checks need `plugins.updates.enabled`.

Marmot keeps each community plugin's download as fetched and checks it against the digest its signed image names whenever it installs the plugin, and checks the binary against that download before every run. A file changed after download is refused with the path to delete; Marmot then downloads it again.

The other `plugins.community.limits.*` keys cap what one run may return: `max_result_bytes`, `max_assets`, `max_lineage`, `max_documentation`, `max_statistics`, `max_run_history`, `max_glossary_terms`, `max_zone_bindings`, `max_string_bytes`, `max_text_bytes`, `max_metadata_keys`, `max_columns`, `max_query_rows` and `max_query_bytes`. A value of `0` keeps the built-in limit.

A community plugin connects only to the hosts its settings name. Before it connects to a private endpoint or opens a local path, the pipeline's owner allows that endpoint or path for the pipeline. Changing the setting withdraws the allowance. When `marmot ingest` runs without a terminal, allow them with `--allow-host` and `--allow-path`, with an `allow:` block in the pipeline file, or with `--yes` for exactly what the settings name:

```yaml
name: warehouse
allow:
  hosts: ["db.internal:5432"]
  paths: ["/data/shop.duckdb"]
runs:
  - kelp-data/warehouse:
      host: db.internal
```

#### Signing in to a community plugin's service

A community plugin can declare a sign-in that Marmot runs for it. For an OAuth sign-in, an administrator creates an OAuth app at the provider with the redirect URI `https://<your Marmot>/api/v1/integrations/oauth/callback`, then registers its client ID and secret with `PUT /api/v1/plugins/community/<namespace>/<name>/sign-ins/<setting>/app`. `GET /api/v1/plugins/community/<namespace>/<name>/sign-ins` lists the sign-ins a plugin declares and whether each is set up. Marmot refuses an OAuth app unless the plugin's approved network rules name both the provider's sign-in and token addresses.

A pipeline's owner then connects once, and Marmot runs the sign-in with PKCE against its own redirect URI. Marmot keeps the client secret and the refresh token encrypted and gives the plugin only a fresh access token in the setting the sign-in names, before each run. Sign-in needs `server.encryption_key`. Replacing or removing the OAuth app, or removing the plugin, ends its connections.

A plugin that declares the GitHub sign-in uses [GitHub connect](./github-app.md) the way the GitHub plugin does. Its token covers only the repositories and the access chosen when the pipeline was connected, and only a plugin whose approved network rules reach `api.github.com:443` gets one.
