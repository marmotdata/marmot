# tableau

The fake is WireMock serving `fixture/mappings`, built from Tableau's documented REST API and Metadata API shapes.
Tableau Server needs a licence and Tableau Cloud an account, so neither runs in the suite. Every mapping except sign-in
requires `X-Tableau-Auth: e2e-session-token` and `Accept: application/json`, and anything unmatched gets a 599 from
`zz-catch-all.json`, which the test fails on.

| Request | Fixture |
|---|---|
| `POST /api/3.24/auth/signin` with personal access token `marmot-e2e` on site `e2e` | site `5ee1f0c0-...0001`, token `e2e-session-token` |
| `POST /api/3.24/auth/signout` | 204 |
| `GET /api/3.24/sites/<site>/projects?pageSize=2&pageNumber=1`, then `pageNumber=2` | Sales, Reporting (under Sales); then Finance |
| `GET /api/3.24/sites/<site>/datasources?pageSize=2&pageNumber=1` | Orders in Sales, Events in Finance |
| `GET /api/3.24/sites/<site>/tasks/extractRefreshes` | FullRefresh Daily for Orders, IncrementalRefresh Weekly for Sales Overview |
| `POST /api/metadata/graphql`, operation `MarmotPublishedDatasources`, `first` 2 | Orders (PostgreSQL `shop.public.orders` and `customers`, field to column mappings, a calculated field and a group field) and Events (Snowflake through custom SQL) |
| `POST /api/metadata/graphql`, operation `MarmotWorkbooks`, `first` 2, `after` null, then `wb-page-2` | Sales Overview (a proxy for Orders, an embedded Targets data source on Databricks `main.sales.targets`, two sheets and a dashboard); then Events Explorer |

GraphQL requests are matched on `operationName` and `variables`, not the query text.

`fixture/remove` answers the first workbook page with `hasNextPage: false`, so Events Explorer drops out. `fixture/break`
changes the Amount field's data type to STRING.

The test seeds the PostgreSQL and Unity Catalog tables the lineage points at. The Snowflake table is not seeded, so its
edge is the run's one unresolved lineage entity.

Sources, read 2026-12-19: the REST API reference at https://help.tableau.com/current/api/rest_api/en-us/REST/rest_api_ref.htm
(Sign In, Sign Out, Query Projects, Query Data Sources, List Extract Refresh Tasks in Site, the JSON forms and the
pagination block) and the Metadata API reference at https://help.tableau.com/current/api/metadata_api/en-us/reference/
(the `workbooksConnection` and `publishedDatasourcesConnection` queries, `Workbook`, `Sheet`, `Dashboard`,
`PublishedDatasource`, `EmbeddedDatasource`, `DatabaseTable`, `DatabaseServer`, `CustomSQLTable`, `ColumnField`,
`CalculatedField`, `Column` and `PageInfo`). Check these when updating the fake.
