# databricks

The fake is the stack's HTTPS proxy (`fakes/proxy`), serving WireMock mappings for `e2e-test.cloud.databricks.com`.
The test sets `host: https://e2e-test.cloud.databricks.com` with a service principal's client ID and secret and turns
on column lineage. The plugin signs in at the workspace's token endpoint and calls it through `HTTPS_PROXY`, and the
proxy answers with a certificate signed by the stack's test CA. Personal access tokens, Marmot's identity and the
Connect to Databricks path are covered by the plugin's unit tests, as are the tools, queries, data preview, the
system-table lineage source and the trigger, which the suite has no route for.

`fixture/mappings/databricks.json` is generated from `plugins/databricks/databricks/testdata/workspace.json`, which the
plugin's unit tests serve too, so the two stay in step. Change the workspace there.

| Endpoint | Fixture |
|---|---|
| `POST /oidc/v1/token` (client credentials, scope `all-apis`) | an access token |
| `GET /api/2.1/unity-catalog/catalogs` | shop, and system (excluded by default) |
| `GET /api/2.1/unity-catalog/schemas?catalog_name=shop` | sales, and information_schema (skipped) |
| `GET /api/2.1/unity-catalog/tables`, two pages by `page_token` | orders (managed Delta, primary and foreign key, partitioned), customers (external Parquet), order_summary (view), daily_revenue (materialized view from a pipeline) |
| `GET /api/2.1/unity-catalog/volumes`, `functions`, `models` and `models/shop.sales.churn/versions` | raw_files, mask_email, churn with two versions |
| `GET /api/2.2/jobs/list?expand_tasks=true` and `jobs/runs/list` per job | load_orders (notebook task, schedule, two runs) and refresh_revenue (pipeline and SQL tasks, no runs) |
| `GET /api/2.2/jobs/runs/get` and `runs/get-output` for the failed run | a task that failed twice, and the error of its last try |
| `GET /api/2.0/pipelines` and `/api/2.0/pipelines/<id>` | revenue_pipeline |
| `GET /api/2.0/sql/warehouses` | Shop warehouse |
| `GET /api/2.0/lakeview/dashboards` | Revenue |
| `GET /api/2.0/lineage-tracking/table-lineage` per table, JSON body | customers to orders through job 1001 and a notebook; orders to a table in a catalog the run does not see; daily_revenue to the dashboard; a query downstream of order_summary |
| `GET /api/2.0/lineage-tracking/column-lineage` per column, JSON body | the column sources of orders.customer_id and of both views; none for the rest |

`fixture/remove` drops job 1002 from the job list. `fixture/break` changes the catalog's comment (P2-27).

Sources: the Databricks REST API reference, https://docs.databricks.com/api/workspace/introduction, for Unity Catalog
(catalogs, schemas, tables, volumes, functions, registered models, model versions), Jobs 2.2 (`jobs/list`,
`jobs/runs/list`, `jobs/runs/get`, `jobs/runs/get-output`), Pipelines (`pipelines`, `pipelines/get`), SQL Warehouses (`warehouses/list`) and Lakeview
(`lakeview/list`); OAuth machine-to-machine sign-in, https://docs.databricks.com/aws/en/dev-tools/auth/oauth-m2m. The
lineage-tracking endpoints are documented by example only, in the data lineage guide's "Retrieve lineage using the
Data Lineage REST API" section; their shapes (`upstreams`/`downstreams` of `tableInfo`, `jobInfos`, `notebookInfos`,
`queryInfos`, `dashboardInfos`, and `upstream_cols`) follow that example and the clients that read them, such as
OpenMetadata's Databricks connector. `jobInfos` and `dashboardInfos` are the least certain of these. Check these when
updating the fake.
