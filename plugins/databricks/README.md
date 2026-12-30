The Databricks plugin catalogues a Databricks workspace through its REST API: the Unity Catalog catalogs with their tables, views, volumes, functions and registered models, and the workspace's jobs, Lakeflow Declarative Pipelines (formerly Delta Live Tables), SQL warehouses and AI/BI dashboards. It needs no SQL driver, and a SQL warehouse only for queries, data previews and system-table lineage.

Each catalog contains every object under it; schemas are not assets of their own. Views are linked to the tables they read, tables to their foreign-key parents, and tables and volumes on cloud storage to the bucket or container the S3, GCS or Azure Blob plugin catalogues. A job runs the pipelines its tasks name, and a pipeline produces the tables it publishes. Table lineage between tables, jobs and dashboards comes from Databricks's lineage API or its lineage system tables.

## Required permissions

Grant the principal:

- `USE CATALOG`, `USE SCHEMA` and `BROWSE` (or `SELECT`) on the catalogs to catalogue, and `EXECUTE` to see functions and models;
- `CAN VIEW` on the jobs, pipelines and dashboards, and `CAN USE` on the SQL warehouses;
- for lineage, `BROWSE` or `SELECT` on the tables, and `SELECT` on `system.access.table_lineage` and `system.access.column_lineage` to read lineage from the system tables;
- for queries and previews, `SELECT` on what it may read and nothing that writes: Marmot runs only single read statements, but they run as the principal;
- for tools, `CAN MANAGE RUN` on the jobs and `CAN MANAGE` on the warehouses and pipelines they act on.

Each job's newest three failed runs carry the error of the first task that failed, from the task's output. Older ones carry the message Databricks lists with the run.

Objects the principal cannot see are not catalogued, and Databricks leaves out lineage it cannot see.

For a service principal, create it in the account console, add it to the workspace and create an OAuth secret for it. To sign in with Marmot's identity instead, create a federation policy that trusts Marmot's issuer and the pipeline's subject, with the workspace URL as the audience: a service principal federation policy, or an account-wide one when no client ID is set. **Connect to Databricks** grants the `all-apis` and `offline_access` scopes, shows only on a Marmot that offers a Databricks connection and cannot be used by `marmot ingest`.

## Naming

Unity Catalog objects get the names the Unity Catalog plugin gives them, such as `mrn://asset/table/unity-catalog@zone/shop.sales.orders`, so a workspace catalogued by both plugins in the same zone yields one asset per object. A table that lineage names but this run did not catalogue, such as one in an excluded catalog, keeps that name, so the edge lands when another pipeline catalogues it. Jobs, pipelines, warehouses and dashboards are named by ID, such as `mrn://asset/job/databricks@zone/1001`, since their names need not be unique.

## Limits

Column lineage through the lineage API costs one call per column; the system tables cost two queries a run instead. Any call the principal is refused fails the run, so a missing grant never withdraws assets. A preview reads the first 20 rows of a table or view. Each query is first sent as `DESCRIBE QUERY`, with which Databricks checks that it is one without running it.
