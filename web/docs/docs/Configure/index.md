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
| `server.encryption_key_file`     | Path of a file that holds the encryption key, which Marmot makes on first start. Set this or `server.encryption_key`, not both | -         |
| `server.allow_unencrypted`       | Allow running without an encryption key, storing credentials unencrypted            | `false`   |
| `server.tls.cert_path`           | Path to server TLS certificate                                                      | -         |
| `server.tls.key_path`            | Path to server TLS private key                                                      | -         |
| `server.tls.ca_cert_path`        | Path to CA cert for client verification (mTLS)                                      | -         |
| `server.tls.min_version`         | Minimum TLS version (`1.2` or `1.3`)                                                | `1.2`     |
| `server.max_request_body_bytes`  | Largest request body Marmot accepts, in bytes                                       | `10485760` (10 MiB) |
| `server.max_ingest_body_bytes`   | Largest request body for an ingestion run's batch (`POST /api/v1/runs/assets/batch`), in bytes | `268435456` (256 MiB) |
| `server.request_body_timeout`    | Seconds a request body may take to arrive                                           | `60`      |
| `server.ingest_body_timeout`     | Seconds an ingestion run's batch may take to arrive                                 | `600`     |

Marmot answers a request whose body is over its limit with `413 Request Entity Too Large` before reading the rest of it. An ingestion run sends every asset it discovered in one request, so its batch has the larger `server.max_ingest_body_bytes`. Raise that if a run with a large catalog is refused, and keep any reverse proxy in front of Marmot at least as generous on that path. Setting either to `0` uses its default, and there is no setting that removes the limit.

A request whose body has not fully arrived within `server.request_body_timeout` seconds, or `server.ingest_body_timeout` for an ingestion run's batch, is answered with `408 Request Timeout`. The time runs from when Marmot has the request's headers until the handler has read the whole body, so a request that takes long to process is not cut off once its body has been read. If runs from a slow network are refused, raise `server.ingest_body_timeout`. Setting either to `0` uses its default, and there is no setting that turns the timeout off.

See [TLS](./tls.md) to set up TLS and the [Helm deployment guide](../Deploy/Helm.md#encryption-key) for managing the encryption key in Kubernetes.

### Encryption key file

With `server.encryption_key_file` set, Marmot makes a random key the first time it starts and writes it to that path, readable only by its own user. It uses the same key on every later start. The folder must exist and Marmot's user needs write access to it. In a container, put the file on a volume. Replicas need to share the same file.

Back the file up whenever you back up the database, and store the two copies apart. A restore needs both, and a backup that holds both protects nothing.

The key protects a copied database or backup: without it, nobody can read the credentials inside. It doesn't protect against someone who has taken over the machine Marmot runs on, because they can read the key too.

Marmot doesn't start, and says why, when:

| What it finds | What to do |
| --- | --- |
| The file can't be read, is empty or doesn't hold a key | Put the key back from your backup, and check that Marmot's user can read the file |
| The file is missing and the database already holds encrypted secrets | Put the file back, because a new key could not read those secrets. If the key is lost, see [Lost encryption key](#lost-encryption-key) |
| `server.encryption_key` is set too | Keep the one that holds the key this Marmot already uses |

To move from `server.encryption_key` to a file, write that same key to the file before you change the setting.

### Lost encryption key

Nothing can read the stored secrets without the key. To start again with a new one:

1. Stop Marmot and back up the database.
2. Delete the keys Marmot made for itself from the database:

   ```sql
   DELETE FROM system_secrets WHERE key IN (
     'jwt_signing_key',
     'workload_identity_signing_keys',
     'workload_identity_signing_key'
   );
   DELETE FROM plugin_serve_keys
     WHERE ca_key IS NOT NULL OR signing_key IS NOT NULL;
   ```

3. With `server.encryption_key_file`, remove the file if it's still there. With `server.encryption_key`, set a new key from `marmot generate-encryption-key`.
4. Start Marmot. Everyone signs in again, and API keys keep working.
5. Enter every stored secret again: pipeline credentials, model API keys, chat bot tokens, webhook URLs, alert source secrets, the GitHub App and the sign-in apps of community plugins.
6. Reset [two-factor sign-in](Authentication/totp.md) for everyone who uses it, enrol again any [plugin that serves queries](../Populating/serve-queries.md) from outside Marmot and have the systems that trust [workload identity](workload-identity.md) read its new keys.
7. [Pages](../pages.md) can't be read with another key. Their owners delete them and make them again.

A Marmot that ran without an encryption key can also be told that its secrets look encrypted, when a stored password or token is a long base64 string. Nothing is lost then: write a key from `marmot generate-encryption-key` to the file yourself, start Marmot and enter that one credential again.

### Session signing key

Marmot signs the tokens behind sign-in sessions, `marmot login` and OAuth apps with a key it generates on first start and keeps in the database. With an encryption key, from `server.encryption_key` or `server.encryption_key_file`, that key is stored encrypted. A key stored unencrypted by an earlier release is encrypted the first time the new release starts, keeping the same key, so nobody is signed out. Without an encryption key the signing key stays unencrypted and Marmot logs a warning at startup, because anyone who can read the database, including a backup, could sign tokens for any user.

If the encryption key changes or is lost, Marmot can't read the stored signing key. It never replaces the key on its own, so a replica with the wrong encryption key can't sign everyone out: Marmot won't start and logs an error about the JWT signing key. Put the previous encryption key back, or follow [Lost encryption key](#lost-encryption-key).

A release from before signing keys were encrypted uses the encrypted value as its key, so after a downgrade everyone signs in again, and again after upgrading back. The same applies to upgrading: once the first replica on the new release starts, replicas still on the earlier release reject every existing session, and sessions they start are rejected by the new release. Upgrade all replicas together rather than one at a time: stop every replica on the earlier release before the first one on the new release starts.

Set `server.root_url` to the address people use, such as `https://marmot.example.com`, before you turn on single sign-on or use `marmot login`. Marmot builds its sign-in callback URLs from it:

```yaml
server:
  root_url: https://marmot.example.com
```

## Database

Marmot needs PostgreSQL 15 or later, and a database user that can create tables and indexes.

| Key                      | Description                              | Default     |
| ------------------------ | ---------------------------------------- | ----------- |
| `database.host`          | PostgreSQL host                          | `localhost` |
| `database.port`          | PostgreSQL port                          | `5432`      |
| `database.user`          | Database username                        | `postgres`  |
| `database.password`      | Database password                        | `postgres`  |
| `database.password_file` | Path of a file that holds the database password. Set this or `database.password`, not both | -           |
| `database.name`          | Database name                            | `marmot`    |
| `database.sslmode`       | SSL mode (disable, require, verify-full) | `disable`   |
| `database.max_conns`     | Maximum open connections                 | `50`        |
| `database.idle_conns`    | Minimum idle connections                 | `25`        |
| `database.conn_lifetime` | Connection lifetime in minutes           | `5`         |
| `database.direct_host`   | The database's own host, when `database.host` is a connection pooler. [Plugin tools](./plugin-tools.md#several-servers) need it. With it, servers also follow changes to [chat bots](./chat.md) and plugins at once rather than within a minute | `database.host` |
| `database.direct_port`   | The port that goes with `database.direct_host` | `database.port` |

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
| `auth.admin_password`            | The password `admin` gets in a new Marmot, best given as `MARMOT_AUTH_ADMIN_PASSWORD`. At least 8 characters. It counts when Marmot starts, as long as `admin` has no password and nobody else is an administrator, or still has the password `admin` of Marmot 0.16 and earlier. Marmot doesn't start then if the password can't be used. See [the first password](access-control.md#the-first-password) | - |
| `auth.first_visitor_setup`       | For 30 minutes after a new Marmot made its database, whoever opens it first can choose the password of `admin` in the browser. `false` always asks for a link. It has no effect when the password is given beforehand | `true` |
| `auth.setup_link`                | In a new Marmot, `admin` has no password until one is chosen, in the browser or through a one-time link from [`marmot setup-link`](../cli.md#marmot-setup-link). `false` gives a new Marmot the password `admin` instead, which has to be changed at the first sign-in; prefer `auth.admin_password`. A Marmot that already has a database keeps its passwords; `true` also replaces the password `admin` there if it was never changed | On for a new database |
| `auth.admin_password_file`       | Path of a file that holds that password, in place of `auth.admin_password`. While the password still counts, Marmot doesn't start if the file is missing or empty. It never starts with both settings | - |
| `auth.setup_link_command`        | The command the setup page and the log give people for a link. Set it when that takes more than the default | `marmot setup-link`, or `docker exec <container> marmot setup-link` in Docker |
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
| `docker.endpoint`              | Address of a [Docker filter](../Populating/docker.md), such as `tcp://docker-proxy:2375`. Marmot makes a daily pipeline for it and runs it at once. This happens once: a pipeline you delete doesn't come back. Without the setting that pipeline is switched off, and what it cataloged stays | - |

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
| `query.serve.replica_address` | Host, or `host:port`, other replicas forward queries and plugin tools to; only needed with several | -       |
| `query.serve.ca_key_uri`      | KMS URI of the serving CA key (ECDSA P-256); stored in the database when unset        | -       |
| `query.serve.signing_key_uri` | KMS URI of the query signing key (ECDSA P-256)                                        | -       |
| `query.serve.approval_key_uri` | KMS URI of the key that signs approvals (ECDSA P-256). Set all 3 keys or none        | -       |

See [serve queries from your network](./serving-plugins.md).

## Language models

Define the models Ask Marmot and agents use. Each entry of `models.connections` takes these settings:

| Key | Description | Default |
| --- | --- | --- |
| `name` | Name people pick the model by. Required | - |
| `protocol` | `openai` for an OpenAI-compatible API or `anthropic`. Required | - |
| `base_url` | Where the API starts, usually ending in `/v1`. Required for `openai` | Anthropic's public API for `anthropic` |
| `model` | The model's name as the server knows it. Required | - |
| `context_tokens` | The model's context window in tokens, at least `32768`. Required | - |
| `location` | Where the model runs: `local`, `private` or `external`. It decides whether the model may receive [sensitive data](./models.md#choose-where-sensitive-data-may-go) | Counts as `external` |
| `private_data` | Whether the model may receive [sensitive data](./models.md#choose-for-each-model), whatever its location: `allowed` or `withheld`. A stricter `models.sensitive_data.allowed` wins | Decided by `location` |
| `max_output_tokens` | Most tokens in one reply, the model's reasoning included | `8000`, or `16000` at `api.openai.com` |
| `effort` | How much the model reasons: `low`, `medium` or `high`, and `xhigh` or `max` for `anthropic` | The model's own |
| `input_price_per_mtok` | US dollars per million input tokens, to estimate what a run cost. Set both prices, or neither for the [list price](models.md#how-marmot-estimates-cost) | The list price |
| `output_price_per_mtok` | US dollars per million output tokens | The list price |
| `cached_input_price_per_mtok` | US dollars per million input tokens read from the provider's cache. Needs both other prices | The input price |
| `api_key_env` | Name of the environment variable that holds the API key | - |
| `api_key_path` | Path to a file that holds the API key | - |
| `api_key` | The API key itself. Set only one of the three key settings | - |

A Claude model at Anthropic's own API can [sign in with a workload identity](./models.md#sign-in-to-anthropic-without-an-api-key) instead of an API key:

| Key | Description | Default |
| --- | --- | --- |
| `identity_token_path` | Path to a file that holds an OIDC token, such as a projected Kubernetes service account token. Marmot reads it again for each sign-in. Required with the next two | - |
| `federation_rule_id` | ID of the federation rule in the Claude Console, `fdrl_...` | - |
| `organization_id` | ID of your Anthropic organisation, a UUID | - |
| `service_account_id` | ID of the rule's service account, `svac_...`. The rule decides the account, so this can stay out | - |
| `workspace_id` | ID of the workspace, `wrkspc_...`. Required when the rule covers more than one | The rule's workspace |

These settings choose the default models:

| Key | Description | Default |
| --- | --- | --- |
| `models.defaults.chat` | Name of the model that answers people in Ask Marmot | Chosen in Marmot |
| `models.defaults.agents` | Name of the model that runs agents | Chosen in Marmot |
| `models.defaults.planning` | Name of the model that takes over a run when the agent is about to make a change | The agent's model |

These settings choose [where sensitive data may go](./models.md#choose-where-sensitive-data-may-go):

| Key | Description | Default |
| --- | --- | --- |
| `models.sensitive_data.allowed` | Models that may receive it: `per_model`, `local_private`, `local` or `any` | Chosen in Marmot, `per_model` at first |
| `models.sensitive_data.untraced` | Whether text Marmot can't trace to the catalog counts as sensitive: `sensitive` or `allowed` | Chosen in Marmot, `sensitive` at first |
| `models.sensitive_data.continue_on` | Name of the model that takes over when another may not receive it | Chosen in Marmot |

These settings control how models are added in Marmot:

| Key | Description | Default |
| --- | --- | --- |
| `models.managed` | Whether only the configuration can add models. Marmot then lists them and refuses to add, change or delete any | `false` |
| `models.find_local` | Whether the form for a first model looks for [Ollama, LM Studio and llama.cpp on Marmot's machine](./models.md#models-marmot-finds-by-itself) | `true` |

An environment variable can't name an entry of a list. To set up one model without a file, use `MARMOT_MODELS_` followed by the setting, such as `MARMOT_MODELS_BASE_URL` or `MARMOT_MODELS_API_KEY`. The same settings can sit directly under `models` in the file.

See [connect language models](./models.md) for examples with Docker, Helm and each provider.

## Agents

Limits for the [agents Marmot runs](./agents.md):

| Key | Description | Default |
| --- | --- | --- |
| `agents.enabled` | Let people create agents and let agents run. Agents also need `query.enabled` | `true` |
| `agents.max_concurrent_runs` | Runs under way at the same time, over all servers | `2` |
| `agents.retention_days` | Days finished runs and their results are kept. `0` keeps them | `90` |
| `agents.tokens_per_month` | Tokens all agents together may use in a calendar month. `0` sets no limit | `0` |
| `agents.defaults.max_steps` | Calls to the model in one run | `25` |
| `agents.defaults.max_queries` | Queries in one run | `20` |
| `agents.defaults.max_rows` | Rows each query returns | `200` |
| `agents.defaults.max_tokens` | Tokens in one run, sent and received | `300000` |
| `agents.defaults.timeout_seconds` | How long one run may take | `600` |
| `agents.ceilings.max_steps` | Highest `max_steps` an agent can be given | `50` |
| `agents.ceilings.max_queries` | Highest `max_queries` | `50` |
| `agents.ceilings.max_rows` | Highest `max_rows` | `1000` |
| `agents.ceilings.max_tokens` | Highest `max_tokens` | `2000000` |
| `agents.ceilings.timeout_seconds` | Highest `timeout_seconds` | `1800` |

A default above its ceiling is lowered to the ceiling.

## Chat

Define the bots people [ask Marmot through in chat](./chat.md). Each entry of `chat.connections` takes these settings:

| Key | Description | Default |
| --- | --- | --- |
| `provider` | `slack`, `discord` or `telegram`. Required | - |
| `name` | Name the bot is listed by | The platform's name |
| `bot_token` | The bot's token. Required, in one of its three forms | - |
| `bot_token_path` | Path to a file that holds the bot's token | - |
| `bot_token_env` | Name of the environment variable that holds the bot's token | - |
| `app_token` | Slack's app-level token. Required for Slack, in one of its three forms | - |
| `app_token_path` | Path to a file that holds the app token | - |
| `app_token_env` | Name of the environment variable that holds the app token | - |

These settings are for all bots:

| Key | Description | Default |
| --- | --- | --- |
| `chat.enabled` | Let Marmot connect to chat services | `true` |
| `chat.approve_from_chat` | Let people [approve changes in a direct message](../Chat/approvals-in-chat.md). When it is set, it can't be changed in Marmot | Chosen in Marmot, where it is on |

To set up one bot without a file, use `MARMOT_CHAT_` followed by the setting, such as `MARMOT_CHAT_PROVIDER` or `MARMOT_CHAT_BOT_TOKEN`. The same settings can sit directly under `chat` in the file.

Links in messages use `server.root_url`. When it isn't set, they use the address the administrator's browser had when connecting the bot. A bot from the configuration has no links without it.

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
| `plugins.autoinstall` | Download core plugins from the registry when they're installed. With `false`, Marmot never downloads a plugin and uses only the plugins directory and the cache | `true`  |
| `plugins.preinstall` | Core plugins to install at startup on top of those pipelines use, such as `[postgresql, kafka]`. `all` installs every plugin the release pins (`MARMOT_PLUGINS_PREINSTALL`, comma separated) | - |
| `plugins.updates.enabled` | Check the signed plugin index for new plugin versions and advisories | `true` |
| `plugins.updates.auto_update` | Plugin updates Marmot applies by itself: `off`, `security` or `patch` | `security` |
| `plugins.updates.check_interval` | Seconds between plugin index checks | `43200` |
| `plugins.updates.index` | OCI reference or `https://` URL of the plugin index | `<registry>/index:latest` |
| `plugins.allowed_file_paths` | Files and directories on the server that a source's file settings, such as a token or certificate file, may name | - |
| `plugins.local_runner.enabled` | Run [plugin tools](./plugin-tools.md) on this server once a pipeline has one switched on. With `false`, they run only on runners of your own | `true` |

See [plugin updates](./plugin-updates.md) for how plugin versions are chosen and changed.

A plugin the server runs reads a file setting as the server, so a source may name only a path in `plugins.allowed_file_paths`. Any other path is refused when the source is saved and again before every run. Paths under `/var/run/secrets`, `/run/secrets`, `/proc` and `/etc` are refused even under a broader entry, unless the entry itself lies inside them. Mount the files plugins need and list them:

```yaml
plugins:
  allowed_file_paths:
    - /mnt/marmot/kubeconfigs
```

The CLI and plugins served from your own network are not checked: their files are their operator's business.

### Community plugins

[Community plugins](../Plugins/community-plugins.md) are published by people outside the Marmot project. An administrator reviews and approves each one at an exact version, and Marmot runs it in a sandbox that allows only what it declared. [Install community plugins](./install-community-plugins.md) covers turning them on, allowing local hosts and files, sign-ins and Kubernetes Runs.

| Key | Description | Default |
| --- | --- | --- |
| `plugins.community.enabled` | Let administrators approve community plugins and pipelines run them. Marmot refuses them while the sandbox self-test fails on this machine | `false` |
| `plugins.community.registry_url` | Where the listing of community plugins is read from | `https://plugins.marmotdata.io` |
| `plugins.community.sandbox.minimum` | The weakest sandbox a community plugin may run in: `restricted` or `namespaces` | `restricted` |
| `plugins.community.sigstore.trusted_root` | A Sigstore trusted root file to check signatures against, in place of the one built into Marmot | - |
| `plugins.community.allowlist` | A file or `https://` URL listing the only plugins that may be approved, one `namespace/name@sha256:<digest>` per line | - |
| `plugins.community.allow_private_hosts` | Let a pipeline's owner allow a community plugin to reach a private, local or loopback endpoint or a Unix socket | `true` |
| `plugins.community.allowed_ports` | The only ports community plugins may connect to. Empty allows any port | - |
| `plugins.community.egress_proxy` | An `http://host:port` proxy that community plugins' connections to public addresses go through | - |
| `plugins.community.limits.memory` | Memory for each plugin process, such as `512MiB` | `8GiB` |
| `plugins.community.limits.max_memory` | The most memory a pipeline may give a plugin process | none |
| `plugins.community.limits.processes` | Processes and threads each plugin may run at once | `1024` |
| `plugins.community.limits.max_processes` | The most processes a pipeline may let a plugin run | none |
| `plugins.community.limits.cpus` | CPUs each plugin may use, held by a cgroup | uncapped |
| `plugins.community.limits.scratch` | Size of each plugin's scratch directory | `256MiB` |
| `plugins.community.limits.run_timeout` | Seconds one run of a community plugin may take | `86400` |
| `plugins.community.limits.min_interval` | Fewest seconds between runs of a community plugin's pipeline | `10` |
| `plugins.community.limits.max_binary_bytes` | Largest plugin binary Marmot downloads for one platform, such as `1GiB` | `1GiB` |
| `plugins.community.limits.max_result_bytes` | Largest result of one run, in bytes | `268435456` |
| `plugins.community.limits.max_assets` | Assets one run may return | `1000000` |
| `plugins.community.limits.max_lineage` | Lineage edges one run may return | `2000000` |
| `plugins.community.limits.max_documentation` | Documentation entries one run may return | `200000` |
| `plugins.community.limits.max_statistics` | Statistics one run may return | `2000000` |
| `plugins.community.limits.max_run_history` | Run history entries one run may return | `500000` |
| `plugins.community.limits.max_glossary_terms` | Glossary terms one run may return | `100000` |
| `plugins.community.limits.max_zone_bindings` | Zone bindings one run may return | `10000` |
| `plugins.community.limits.max_string_bytes` | Bytes in one name or other short string | `4096` |
| `plugins.community.limits.max_text_bytes` | Bytes in one description or document | `1048576` |
| `plugins.community.limits.max_metadata_keys` | Metadata keys on one asset | `2000` |
| `plugins.community.limits.max_columns` | Columns in one asset's schema | `20000` |
| `plugins.community.limits.max_query_rows` | Rows one query may return | `1000000` |
| `plugins.community.limits.max_query_bytes` | Bytes one query may return | `536870912` |

A limit set to `0` or left empty keeps its default.

The signed plugin index that [plugin updates](./plugin-updates.md) read can also withdraw a community plugin. When it blocks a version, or every plugin of a publisher, Marmot disables the plugin, stops its running processes and records the reason and any fixed version in the plugin's history. An administrator can then update it to a version that is not blocked. An advisory against a community plugin, or its removal from the registry, is recorded in the same history and changes nothing else. These checks need `plugins.updates.enabled`.

Marmot keeps each community plugin's download as fetched and checks it against the digest its signed image names whenever it installs the plugin, and checks the binary against that download before every run. A file changed after download is refused with the path to delete; Marmot then downloads it again.

An OAuth app for a community plugin's sign-in can also be registered with `PUT /api/v1/plugins/community/<namespace>/<name>/sign-ins/<setting>/app`, and `GET /api/v1/plugins/community/<namespace>/<name>/sign-ins` lists the sign-ins a plugin declares and whether each is set up. Marmot refuses an OAuth app unless the plugin's approved network rules name both the provider's sign-in and token addresses.
