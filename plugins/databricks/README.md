The Databricks plugin catalogues a Databricks workspace through its REST API: the Unity Catalog catalogs with their tables, views, volumes, functions and registered models, and the workspace's jobs, Lakeflow Declarative Pipelines (formerly Delta Live Tables), SQL warehouses and AI/BI dashboards, with the lineage Databricks records between them. It needs no SQL driver, and a SQL warehouse only for queries, data previews and the system-table lineage source.

Unity Catalog objects get the same MRNs the Unity Catalog plugin gives them, such as `mrn://asset/table/unity-catalog@zone/shop.sales.orders`, so a workspace catalogued by both plugins in the same zone yields one asset per object. Jobs, pipelines, warehouses and dashboards are named by their IDs, such as `mrn://asset/job/databricks@zone/1001`, since their names need not be unique.

## What it finds

- Each catalog `CONTAINS` every object under it. Schemas are not assets of their own, and `information_schema` is skipped. The `system`, `__databricks_internal` and `samples` catalogs are left out unless `exclude_catalogs` is changed.
- A view or materialized view gets a `VIEW_OF` edge from each table it reads, and a table with foreign keys a `FOREIGN_KEY` edge to each parent table.
- A table or volume on cloud storage gets a `FEEDS` edge from its bucket or container, which the S3, GCS or Azure Blob plugin catalogues.
- A job with a pipeline task `RUNS` that pipeline, and a pipeline `PRODUCES` the tables it publishes.
- Each job carries its recent runs as run history, up to `run_history_limit`.
- Table lineage comes from the lineage-tracking API: a table that feeds another gets a `FEEDS` edge, a job that reads a table is fed by it, a job that writes one `PRODUCES` it, and a dashboard is fed by the tables it reads. With `include_column_lineage`, each edge also carries the columns behind it, at one API call per column.

A table that lineage names but this run did not catalogue, such as one in an excluded catalog, keeps its Unity Catalog MRN, so the edge lands when another pipeline catalogues it.

Set `lineage_source` to `system_tables` to read lineage from `system.access.table_lineage` and `system.access.column_lineage` on the configured warehouse instead, over the last `lineage_days` days. That makes two queries a run in place of one call per table, and needs `SELECT` on those system tables. Set it to `none` to skip lineage.

## Signing in

**Connect to Databricks.** On a Marmot that offers a Databricks connection, select **Connect to Databricks**: you sign in to the workspace with OAuth, granting the `all-apis` and `offline_access` scopes, and Marmot gives the plugin a fresh access token before each run, so the pipeline sees what you can see. A Marmot without such a connection does not show the option, and `marmot ingest` cannot use a connection.

**Service principal.** Create a service principal in the account console, add it to the workspace, create an OAuth secret for it and set `client_id` and `client_secret`. The plugin signs in at the workspace's `/oidc/v1/token` endpoint and refreshes its token as it runs. This is the way to go for a pipeline that runs unattended.

**Personal access token.** Set `token`. Tokens expire, so prefer a service principal for a pipeline.

**Marmot's identity.** On a Marmot that issues identity tokens, the pipeline can sign in with no secret at all. Marmot swaps the pipeline's identity token for a Databricks token at `/oidc/v1/token`, through a federation policy that trusts Marmot's issuer and the pipeline's subject, with the workspace URL as the audience. Set `client_id` to the application ID of a service principal with a service principal federation policy, or leave it empty for an account-wide policy.

## Required permissions

Grant the principal:

- `USE CATALOG`, `USE SCHEMA` and `BROWSE` (or `SELECT`) on the catalogs to catalogue, and `EXECUTE` to see functions and models.
- `CAN VIEW` on the jobs, pipelines and dashboards, and `CAN USE` on the SQL warehouses. Objects it cannot see are not catalogued.
- For lineage, `BROWSE` or `SELECT` on the tables; lineage the principal cannot see is left out by Databricks.

Any call the principal is refused fails the run, so a missing grant never withdraws assets.

## Queries and data preview

Set `warehouse_id` to a SQL warehouse for queries and data previews. Marmot runs only single read statements (`SELECT`, `WITH`, `VALUES`, `TABLE`) through the Statement Execution API, but the statement runs as the plugin's principal, so grant it `SELECT` on what it may read and nothing that writes. A preview reads the first 20 rows of a table or view.

## Tools

The plugin can run and repair jobs, start and stop SQL warehouses and pipelines, and read run, pipeline and warehouse state. Each write plans first: it reads the target, refuses one in the wrong state, and names the state it saw, and the write goes ahead only if that state still holds. The pipeline file's `tools` block lists what may change, and an empty list allows no writes:

```yaml
name: databricks-prod
runs:
  - databricks:
      host: https://dbc-a1b2c3d4-e5f6.cloud.databricks.com
      tools:
        job_ids: [1001]
        warehouse_ids: ["4b9b953939869799"]
        pipeline_ids: []
```

| Tool | Does | Undone by |
| --- | --- | --- |
| `run_job` | Starts a run of a job with its saved settings; asking twice from the same task run starts one run | none |
| `cancel_job_run` | Cancels a run that has not finished | none |
| `repair_job_run` | Re-runs the failed and skipped tasks of a failed run | none |
| `start_warehouse`, `stop_warehouse` | Starts or stops a SQL warehouse | each other |
| `start_pipeline_update` | Starts an incremental update of an idle or failed pipeline, never a full refresh | none |
| `stop_pipeline` | Stops a pipeline's running update | none |
| `get_job_run`, `list_job_runs`, `get_pipeline_update`, `get_warehouse` | Read state, with each failed task's error | read only |

Every write is rated costly, since runs and warehouses spend compute. The principal needs `CAN MANAGE RUN` on the jobs, `CAN MANAGE` on the warehouses and pipelines it acts on.

## Triggers

`job_run_failed` fires once for each job run that finishes failed, timed out, with an internal error, skipped at its concurrency limit or after an upstream task failed. It polls the runs that completed since the watch started, every `poll_seconds` (60 by default), for the jobs in `job_ids` or every job the principal can see.

## Limits

The plugin reads 100 objects a page and retries a call Databricks rate-limits, after its `Retry-After`, up to four times.
