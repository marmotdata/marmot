The Hightouch plugin catalogues a Hightouch workspace's sources, models, destinations, each sync as a pipeline, and the objects syncs write in each destination, such as a Salesforce `Contact`. It draws lineage from the warehouse to the business tools Hightouch sends data to: each source contains its models, a warehouse table or dbt model feeds the model built on it, a model feeds each of its syncs, and each sync produces the objects it writes. With column lineage on, each model column links to the destination field a sync maps it to. A sync whose configuration names no object, such as an audience sent to an ad platform, produces its destination. Models written in SQL get no lineage from the tables they query: the SQL is kept in metadata but not parsed.

## Required permissions

Create a workspace API key in Hightouch under **Settings > API keys**. Discovery and the read tools need a user group that can view sources, models, destinations and syncs; the write tools need one that can manage the syncs they change. Hightouch attributes API changes to the user who created the key, so the plugin also writes the task run, chat turn or MCP call and the person behind each write to its log.

## Naming

Warehouse tables get the identity their own plugin gives them, so a table this plugin links to and the warehouse's plugin catalogues is one asset. Hightouch writes a table model's table as `table`, `schema.table` or `database.schema.table`, and the missing levels come from the source's database and schema. Snowflake, BigQuery, Databricks (Unity Catalog), Redshift, PostgreSQL and MySQL sources are supported; a missing schema defaults to `PUBLIC` on Snowflake, `default` on Databricks and `public` on Redshift and PostgreSQL. Table models on other sources are catalogued without upstream lineage.

A model built on a dbt model links to the dbt plugin's model. Set the dbt zone when the dbt pipeline has one. dbt Cloud models carry no database or schema, so they get no dbt lineage.

Tables in a warehouse reached by host (Redshift, PostgreSQL and MySQL) carry the host and port from the source's configuration as a hint, and Marmot picks the zone that owns that address. When that is not enough, or for Snowflake, BigQuery and Databricks, name the zone for a source's tables in source zones.

## What is read

From a source's configuration the plugin keeps only the host, account, project, catalog, database and schema; no credential is read. Every list is read in full before anything is sent, and a list that fails fails the run, so a denied read never empties the catalog. A sync's status and last run time change with every run, so they are left out of metadata; the tools and the trigger report them. Destination object fields have type `unknown`, because Hightouch does not report destination field types, and static and template mappings are left out because they copy no model column.

## Limits

Hightouch accepts 200 requests per 10 seconds per workspace. A rate-limited request is retried after Hightouch's `Retry-After`, up to a minute; a longer wait fails the run.
