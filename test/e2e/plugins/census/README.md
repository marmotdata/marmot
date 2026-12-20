# census

The fake is the stack's HTTPS proxy (`fakes/proxy`), serving WireMock mappings for `https://app.getcensus.com`.
The plugin has no endpoint setting, so it reaches the fake through `HTTPS_PROXY`.

Each mapping matches `Authorization: Bearer census_e2e_token`, `Accept: application/json`, the path under `/api/v2`
and the list query `page`, `per_page=100` and `order=asc`. Every response carries the `status`, `data` and
`pagination` envelope.

| Endpoint | Fixture |
|---|---|
| `GET /sources` | `warehouse` (Snowflake) and `shop-pg` (PostgreSQL at `pg.e2e.internal`) |
| `GET /datasets` | two pages: SQL dataset `Contacts` (`next_page: 2`), then `Orders` |
| `GET /sources/1/filter_segments` | segment `Priority contacts` on dataset 10, with one cohort |
| `GET /sources/2/filter_segments` | none |
| `GET /activations` | Salesforce, Facebook and HubSpot destinations |
| `GET /syncs` | a table sync into Salesforce `Contact` (primary identifier, two column mappings and a constant), dataset syncs into `Lead` and HubSpot `contacts`, a paused dbt-model sync into `Account` whose dataset the dataset list does not return, a segment sync into Facebook that names no object, and a table sync into HubSpot `deals` |

`fixture/remove` deletes the `deals` sync. `fixture/break` maps the `Contact` sync's `EMAIL` column to `EmailAddress`.

Source: the Activations (formerly Census) REST API V2 reference, read 2026-12-20:
https://fivetran.com/docs/activations/rest-api/api-reference/introduction (base URLs and regions),
https://fivetran.com/docs/activations/rest-api/api-reference/migrate-v1-to-v2 (V1 retirement on 2027-01-15, models
replaced by datasets, destinations as activations), and the V2 pages under
https://fivetran.com/docs/activations/rest-api/api-reference/v2/activations-apis/: `sources/list-sources`,
`datasets/list-datasets`, `sources/segments/list-segments`, `activations/list-activations`, `syncs/list-syncs`,
`syncs/fetch-sync` (the `source_attributes` table, dataset, model, segment and cohort shapes, `mappings` with
`from.type` `column`, `constant_value` and `liquid_template`, and `mode.triggers`), `syncs/update-a-sync`,
`syncs/trigger-a-sync-run`, `syncs/sync-runs/list-sync-runs` and `syncs/sync-runs/fetch-sync-run`. Check these when
updating the fake.
