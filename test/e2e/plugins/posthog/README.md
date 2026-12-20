# posthog

The fake is the stack's HTTPS proxy (`fakes/proxy`), serving WireMock mappings for `https://us.posthog.com`, the
plugin's default host, so the test leaves `host` unset and exercises the same address PostHog Cloud users get.
Self-hosting PostHog needs far more memory than CI has.

Each mapping matches `Authorization: Bearer phx_e2e_key`, `Accept: application/json`, the path and the exact query
the plugin sends (`limit=100`, `offset` or its absence, and each endpoint's filters).

| Endpoint | Fixture |
|---|---|
| `GET /api/organizations/`, `.../projects/` | one organization with Web app (12345) and Sandbox; the pipeline keeps Web app |
| `GET event_definitions/` | two pages: `$pageview` and `Signed Up`, then `checkout completed` |
| `GET property_definitions/` | per event (`event_names`, `filter_by_event_names=true`), then all event and all person properties |
| `GET dashboards/`, `insights/?basic=true&saved=true` | two dashboards; trends, funnel, SQL and retention insights, one tile deleted |
| `GET cohorts/?basic=true`, `feature_flags/` | a dynamic and a static cohort; a boolean flag targeting a person property and a multivariate flag |
| `GET external_data_sources/`, `warehouse_tables/`, `warehouse_saved_queries/` | a Postgres and a Stripe source, their tables, a table over S3 files, a view and a test view |
| `POST warehouse_saved_queries/view-1/ancestors/` | `{"level":1}` answers the two tables and an unknown id |
| `GET batch_exports/` | Snowflake, S3 and HTTP destinations |

`fixture/remove` drops `pricing-test` from the flag list. `fixture/break` changes the description of `$pageview`.

Source: PostHog's published OpenAPI 3.1 schema, served at https://us.posthog.com/api/schema/ (read on 2026-12-20):
`PaginatedOrganizationList`, `ProjectBackwardCompatBasic`, `EnterpriseEventDefinition`, `EnterprisePropertyDefinition`,
`Insight` (with the fields `InsightBasicSerializer` returns for `basic=true`), `DashboardBasic`, `Cohort`,
`FeatureFlag`, `ExternalDataSourceSerializers`, `Table`, `DataWarehouseSavedQueryMinimal`, `SavedQueryAncestors`,
`BatchExport` and its destination configs. Source `job_inputs` keys follow PostHog's generated source configs
(`products/warehouse_sources/.../generated_configs/postgres.py`). Check these when updating the fake.
