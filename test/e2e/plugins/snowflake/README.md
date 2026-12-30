# snowflake fake

The snowflake plugin speaks only the Snowflake SQL API v2 and has a `url` setting, so the test points it at WireMock (`wiremock/wiremock:3.13.3`, Apache-2.0), which passes most statements to [fakesnow](https://github.com/tekumara/fakesnow) 0.14.2 (Apache-2.0), a Snowflake emulator on DuckDB that serves the SQL API with `fakesnow -s`. There is no official Snowflake emulator.

fakesnow serves `SHOW DATABASES`, `SHOW STAGES`, `SHOW PRIMARY KEYS IN SCHEMA`, the `INFORMATION_SCHEMA` views `SCHEMATA`, `TABLES`, `VIEWS` and `COLUMNS`, `LATERAL FLATTEN` over `ARRAY` columns, `DATEADD`, bindings and result partitions of 10,000 rows. `fixture/seed.sql` builds the `ANALYTICS` database and `SNOWFLAKE.ACCOUNT_USAGE` as plain tables in the shape of Snowflake's views (`TAG_REFERENCES`, `OBJECT_DEPENDENCIES`, `ACCESS_HISTORY`, `TASK_HISTORY`, `QUERY_HISTORY`), so tags, lineage, data queries, previews and the `table_query_history` tool run against real rows.

fakesnow cannot create or show tasks, run the `TASK_HISTORY` table function, streams, pipes, dynamic tables, warehouses, functions or procedures, run `EXPLAIN` or `ALTER WAREHOUSE`, or take the `parameters` field tool statements set the query tag with. WireMock answers those from `fixture/mappings`, matched on the `/* marmot:<name> */` marker every plugin statement starts with and on the database it names. Response bodies follow Snowflake's SQL API reference (https://docs.snowflake.com/en/developer-guide/sql-api/reference, read 2026-12-20) for the envelope, and the column lists of the `SHOW` commands and `INFORMATION_SCHEMA` views in Snowflake's SQL command reference, never shapes taken from the plugin.

| Mapping | Statement | Answer |
|---|---|---|
| `analytics-*.json` | `SHOW DYNAMIC TABLES`, `SHOW STREAMS`, `SHOW TASKS` and the `PIPES`, `FUNCTIONS` and `PROCEDURES` views for `ANALYTICS` | no rows |
| `analytics-foreign-keys-*.json` | `SHOW IMPORTED KEYS IN SCHEMA` for each schema of `ANALYTICS` | `RAW.ORDERS` references `RAW.CUSTOMERS`; none in `MART` |
| `pipelines-*.json` | every per-database statement for `PIPELINES`, which exists in fakesnow only so `SHOW DATABASES` lists it | one schema, `ETL`, with a dynamic table, a materialised view, a Snowpipe target table, a stage, a pipe, a stream on `ANALYTICS.RAW.ORDERS`, two chained tasks, a function and a procedure |
| `pipelines-tasks.json`, `pipelines-tasks-result.json` | `SHOW TASKS IN DATABASE "PIPELINES"` | 202 with a statement handle, then the rows on `GET` of that handle |
| `warehouses-throttled.json`, `warehouses.json` | `SHOW WAREHOUSES` | 429 with `Retry-After: 1` once (scenario `throttle`), then two warehouses |
| `tool-*.json` | `SHOW WAREHOUSES LIKE 'TRANSFORM_WH'`, `ALTER WAREHOUSE "TRANSFORM_WH" SUSPEND` and `RESUME` | the warehouse's state, moved by the `ALTER` statements (scenario `transform_wh`) |
| `task-failures.json` | `TASK_HISTORY` of `PIPELINES` for the `task_failed` trigger | one failed run of `ETL.BUILD_DAILY`, completed a minute after the request through WireMock's response templating, so the run lands after the watch began |
| `explain-events.json` | `EXPLAIN USING JSON SELECT N, KIND FROM ANALYTICS.RAW.EVENTS ...` | a plan scanning `ANALYTICS.RAW.EVENTS` |
| `revoked-token.json` | any statement with `Authorization: Bearer e2e-revoked` | 401, code 390303 |
| `zz-fakesnow.json` | anything else | passed to fakesnow |

Every mapping requires the token `e2e-pat` sent as a `PROGRAMMATIC_ACCESS_TOKEN`. The test resets the scenarios and the request journal first, and fails on any request no mapping answered.

The OSS server has no endpoint for plugin tools or `FetchSampleData`, so `fixture/toolcall`, its own module like `plugins/sqlite/fixture/mkdb`, drives the plugin binary built from this tree over the plugin gRPC protocol, one process per call as the host does, and watches the `task_failed` trigger until its first event. The removal step drops `ANALYTICS.MART.CUSTOMER_TOTALS` in fakesnow (`fixture/remove.sql`); `fixture/break.sql` renames a column for `E2E_BREAK_FIXTURE=1`.
