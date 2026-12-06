The Prefect plugin catalogues Prefect 3 flows from Prefect Cloud or a self-hosted server. Each flow becomes a Pipeline carrying its deployments, schedules and tags, and recent flow runs are recorded as run history. Each distinct task of the flow's most recent run becomes a Task named `<flow>.<task>` in its MRN, linked to its flow by a `CONTAINS` edge and to the tasks it consumed by `DEPENDS_ON` edges.

## Signing in

Prefect Cloud takes an `api_key`. A self-hosted server with authentication enabled takes `auth_string`, a `user:password` pair; one without authentication needs neither.

`host` is the API URL; `/api` is added when it is left off. For Prefect Cloud, use the workspace URL: `https://api.prefect.cloud/api/accounts/<account>/workspaces/<workspace>`.

Set `zone` when you catalogue more than one Prefect server. It becomes part of every MRN, for example `mrn://asset/pipeline/prefect@prod/nightly-etl`.

## Table lineage

On Prefect Cloud, the Assets API reports the tables and buckets a flow run read and wrote, which become `FEEDS` and `PRODUCES` edges to the assets other plugins own. A self-hosted server has no such API, so only the flow's own structure is discovered there.

Tables are named as their own plugin names them, for example `<database>.<schema>.<table>` for PostgreSQL and `<database>.<table>` for MySQL. When the asset key names a PostgreSQL, MySQL, MariaDB or ClickHouse server, the edge carries that host as a hint so Marmot can pick the right zone.
