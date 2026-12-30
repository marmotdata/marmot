The Lightdash plugin catalogues a Lightdash organization: projects with their warehouse and dbt settings, spaces, explores with their dimensions and metrics as columns, saved charts and dashboards. Lineage runs from the dbt models and warehouse tables each explore is built on, through explores and charts, to dashboards. It works with Lightdash Cloud and self-hosted Lightdash.

A chart saved inside a dashboard belongs to that dashboard rather than to a space, and charts built in the SQL runner are not catalogued. Time-interval dimensions such as `orders_ordered_at_day` are left out in favour of the dimension they come from, and an explore that fails to compile is recorded with its errors and without columns.

## Required permissions

Create a personal access token under **Settings > Personal access tokens**, or use a service account token. The token's user needs view access to the projects, spaces and content to catalog: the Viewer project role covers discovery. Tools need more: Interactive Viewer to run charts, Editor to move content and send scheduled deliveries, and Developer to refresh a dbt project and read validation results. Lightdash records each change against the token's user, so the plugin also logs the task run, chat turn or MCP call and the person behind it.

## Naming

Spaces, charts and dashboards are named by their Lightdash UUIDs, so renaming one keeps everything people added to it. Explore columns are named by the field IDs charts and query results use, such as `orders_status`.

Each table of an explore, the base table and every join, links to two upstream assets. The dbt model it was built from gets the MRN the dbt plugin gives it, named by the relation dbt built, so an alias counts; set the dbt zone to the zone of the dbt plugin that catalogues the same project. The warehouse table it reads gets the MRN the warehouse's own plugin gives it, for Snowflake, BigQuery, Databricks (Unity Catalog), PostgreSQL, Redshift, Trino, ClickHouse, Athena (Glue) and DuckDB. Set the warehouse zone to the zone of the warehouse's plugin; without it, PostgreSQL and Redshift tables carry the connection's host and port as a hint for Marmot to resolve. To catalog projects on different warehouses in different zones, run one pipeline per project.

Tables are always named as tables: Lightdash does not say how a model is materialized, so a model built as a view links to a table of the same name. Explores built on SQL rather than a dbt model get no upstream lineage.

## What is read

Warehouse and dbt credentials are never read; Lightdash leaves them out of its answers, and the plugin reads only the names of places. Dashboards record their owner's email address, and charts and dashboards the name of whoever last changed them. View counts are left out because they change all day. A plan to send a scheduled delivery lists its email recipients and Slack channels; Microsoft Teams and Google Chat destinations show only their type, because their webhook URLs are secrets.

## Limits

Any read that fails fails the whole run, so a denied read never wipes metadata or reads as a removal. Reads are retried on rate limits and server errors, up to a minute per wait. Projects deployed with the Lightdash CLI have nothing to pull, so refreshing their dbt project is refused; deploy those with the CLI.
