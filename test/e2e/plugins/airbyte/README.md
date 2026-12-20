# airbyte fake

The airbyte plugin talks to the Airbyte public API at the address in `api_url`, so the test points it at WireMock (`wiremock/wiremock:3.13.3`, Apache-2.0) serving declarative mappings under `/api/public/v1`, the path a self-managed Airbyte serves the API on. Real Airbyte runs only on Kubernetes (`abctl` starts a kind cluster and needs about 8 GB), which is too heavy for this suite.

Source of truth: the Airbyte public API OpenAPI description, `airbyte-api/server-api/src/main/openapi/api.yaml` in https://github.com/airbytehq/airbyte-platform at commit `31c1d294416950d5211e78d14d71ce52279e3583` (2026-11-02), and the connector configuration schemas in `api_documentation_sources.yaml` and `api_documentation_destinations.yaml` beside it. Response bodies use only fields those documents define for `WorkspaceResponse`, `SourceResponse`, `DestinationResponse`, `ConnectionResponse` and `PublicAccessTokenResponse`; connector configurations use the keys of `source-postgres`, `source-stripe`, `destination-snowflake` and `destination-bigquery`, with secrets masked as the API returns them.

| Mapping | Documented operation | Request |
|---|---|---|
| `token.json` | `createAccessToken` | `POST /applications/token` with the client ID, client secret and `grant-type: client_credentials` |
| `workspaces.json` | `listWorkspaces` | `GET /workspaces?workspaceIds=<id>&limit=100&offset=0` with the bearer token |
| `sources.json` | `listSources` | `GET /sources?...`, a Postgres source and a Stripe source |
| `destinations.json` | `listDestinations` | `GET /destinations?...`, a Snowflake destination and a BigQuery destination |
| `connections.json` | `listConnections` | `GET /connections?...`, Postgres to Snowflake with a prefix, selected fields and a hashing mapper, and an inactive Stripe to BigQuery connection that uses the source namespace |
| `zz-catch-all.json` | none | anything else returns 599, so nothing passes through; it has a fixed id and the test fails on any request it answered |

Each list returns fewer objects than the page size, so one page is the whole list. `fixture/remove/` and `fixture/break/` hold higher-priority mappings the test posts to `/__admin/mappings` for the removal step (the Stripe connection is no longer listed) and for `E2E_BREAK_FIXTURE=1` (a stray source).

The test creates the Postgres, Snowflake and BigQuery table assets the connections read and write, as those plugins would, so the lineage to them is written and asserted. It leaves `e2e-project.lake.refunds` uncatalogued, so that edge is the one declared in `unresolved_lineage`.

The plugin's tools and trigger change or watch jobs, which the suite's harness cannot call; they are covered by the plugin's own tests, including `plugins/airbyte/main_test.go`, which runs a read tool and a write tool through the built binary.
