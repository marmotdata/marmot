The Looker plugin catalogues a Looker instance through its API 4.0: folders, LookML projects, models, explores and views, database connections, Looks, dashboards and their tiles. Lineage runs from the warehouse tables views read, through views and explores, to Looks, tiles and dashboards. Embed folders and LookML dashboards are never catalogued, and a tile that merges several queries is catalogued without an upstream explore.

## Required permissions

Create an API key for a Looker user under **Admin > Users > Edit keys**. The user needs to see the LookML, connections, folders and content to catalog: the Admin role, or a role with `see_lookml`, `see_lookml_dashboards`, `see_user_dashboards`, `see_looks`, `explore` and `see_users` on the models in scope. Connections need the Admin role or `see_datagroups`; turn off connections and lineage without it.

Tools need more: `see_schedules` and `create_schedules` to send a schedule, `save_content` with Manage Access on both folders to move content, and `develop` to validate a project. Looker records each change against the API key's user, so the plugin also logs the task run and the person behind it.

## Naming

Folders, Looks and dashboards are named by their Looker IDs, so renaming one keeps everything people added to it.

Each view's `sql_table_name` is read through the Looker connection its explore uses and named the way the warehouse's own Marmot plugin names the table, for Snowflake, BigQuery, Databricks (Unity Catalog, three-level names only), PostgreSQL, Redshift, SQL Server, MySQL, MariaDB and ClickHouse. Levels a name leaves out come from the connection: its database and schema, `public` or `dbo` as the default schema, and for BigQuery the project Looker keeps in the connection's host. Set connection zones to put a connection's tables in a Marmot zone; without it, tables on servers reached by host carry the host as a hint for Marmot to resolve. Derived tables, Liquid-templated names and other dialects get no warehouse lineage.

## What is read

Connections are catalogued without their credentials. Owners are the email addresses of the users who own each Look and dashboard and created each folder; a user Looker no longer has leaves the content without an owner. View counts, favourites and the last time content was viewed are left out because they change all day. A plan to send a schedule lists its email recipients; other destinations, such as webhooks, show only their type, because their addresses may hold secrets.

Personal folders are left out with their Looks and dashboards unless you turn them on. If everything a pipeline cataloged becomes personal at once, the tiles of a dashboard the API key can't read any more, or past the first 200 dashboards, stay with their titles until a run finds something to catalog.

## Limits

Any read that fails fails the whole run, so a denied read never wipes metadata or reads as a removal. Reads are retried on rate limits and server errors, up to a minute per wait.
