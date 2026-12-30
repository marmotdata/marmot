The Prefect plugin catalogues Prefect 3 flows from Prefect Cloud or a self-hosted server. Each flow becomes a pipeline carrying its deployments, schedules and tags, with recent flow runs as run history and the error of each run that failed. Each distinct task of the flow's most recent run becomes a task contained by its flow, with dependency edges to the tasks it consumed.

Flows that declare assets with `@materialize` (Prefect 3.4 and later) get lineage to the tables and buckets other plugins catalogue: an asset a run read feeds its flow, and an asset it materialized is produced by it. The plugin reads these from Prefect's asset events and, on Prefect Cloud, its Assets API.

## Before you start

Prefect Cloud takes an API key and the workspace URL, `https://api.prefect.cloud/api/accounts/<account>/workspaces/<workspace>`. A self-hosted server with authentication enabled takes a `user:password` pair; one without authentication needs neither.

On Prefect Cloud, discovery needs a workspace role that can read flows, deployments, flow runs and events, such as Viewer. Tools that change Prefect act only on the deployments listed under `tools.deployments`, which is empty unless you set it; for those the role must also let it edit deployments and create and update flow runs, such as Developer.

## Naming

A task is named by its flow and task, for example `mrn://asset/task/prefect/nightly-etl.load`. Set `zone` when you catalogue more than one Prefect server, for example `mrn://asset/pipeline/prefect@prod/nightly-etl`.

Asset keys are named as the owning plugin names the asset: `<database>.<schema>.<table>` for PostgreSQL, Redshift and Snowflake, `<database>.<table>` for MySQL, MariaDB and ClickHouse, `<project>.<dataset>.<table>` for BigQuery, the Unity Catalog table for a `databricks://` key, and the bucket for S3 and GCS. When the key names a PostgreSQL, MySQL, MariaDB, ClickHouse or Redshift server, the edge carries that host so Marmot can pick the right zone.

## Limits

Prefect deletes events after its retention period, seven days by default on a self-hosted server. A flow that has not run within that period loses its asset lineage until it runs again.
