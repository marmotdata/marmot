The Prefect plugin catalogues Prefect 3 flows from Prefect Cloud or a self-hosted server. Each flow becomes a pipeline carrying its deployments, schedules and tags, with recent flow runs as run history. Each distinct task of the flow's most recent run becomes a task contained by its flow, with dependency edges to the tasks it consumed.

On Prefect Cloud, the Assets API reports the tables and buckets a flow run read and wrote, which become lineage to the assets other plugins catalogue. A self-hosted server has no such API, so only the flow's own structure is discovered there.

## Before you start

Prefect Cloud takes an API key and the workspace URL, `https://api.prefect.cloud/api/accounts/<account>/workspaces/<workspace>`. A self-hosted server with authentication enabled takes a `user:password` pair; one without authentication needs neither.

## Naming

A task is named by its flow and task, for example `mrn://asset/task/prefect/nightly-etl.load`. Set `zone` when you catalogue more than one Prefect server, for example `mrn://asset/pipeline/prefect@prod/nightly-etl`.

Tables are named as their own plugin names them, for example `<database>.<schema>.<table>` for PostgreSQL and `<database>.<table>` for MySQL. When the asset key names a PostgreSQL, MySQL, MariaDB or ClickHouse server, the edge carries that host so Marmot can pick the right zone.
