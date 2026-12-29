The Census plugin reads the Census Activations management API (version 2) and catalogues a workspace's sources, datasets, segments, destinations, syncs and the objects syncs write in each destination, such as a Salesforce `Contact`. It draws lineage from warehouse tables through datasets, segments and syncs to those objects, with column lineage from each source column to the destination field a sync maps it to. A sync whose configuration names no object links to its destination.

Census calls a destination paired with a source an activation, and the API names destinations by activation ID. Datasets are Census's models, catalogued as Model assets with their columns and types. From a source's connection the plugin keeps only the host, account, project, catalog and database; no credential, and no record a sync sends, is read.

## Before you start

Create a personal access token for the Activations API under your user settings in Census. The token has the permissions of the user who created it: discovery and the read tools need a user who can view sources, datasets, segments, destinations and syncs, and the write tools one who can edit the syncs they change. Census attributes API changes to that user, so the task run, chat turn or MCP call and the person behind each write are also written to the plugin's log.

## Naming

Census objects are named by ID, for example `mrn://asset/pipeline/census/<sync-id>`, and a destination object as `<activation-id>.<object>`.

Warehouse tables are named the way their own plugin names them, from Census's catalog, schema and table; an empty catalog comes from the source's connection. Snowflake, BigQuery, Databricks (Unity Catalog), Redshift, PostgreSQL and MySQL sources are linked; for MySQL, Census's schema is the database. Table syncs on other sources get no upstream lineage. Redshift, PostgreSQL and MySQL tables carry the host and port from the source's connection, so Marmot can pick the zone that owns that address; for Snowflake, BigQuery and Databricks, name the zone in `source_zones`.

## Limits

Datasets written in SQL get no lineage from the tables they query: the SQL is kept in the dataset's metadata but not parsed. A sync built on a dbt model carries its dataset in the sync itself, catalogued with its compiled SQL, but Census does not say which dbt model it is, so it gets no link to the dbt plugin's model; sync from the table the dbt model builds to get table lineage. Destination fields have type `unknown`, because Census does not report them, and constant and Liquid template mappings copy no source column, so they add no column lineage.

Every list is read in full before anything is sent, and a list that fails fails the run, so a denied read never empties what the catalog holds. A sync's status and a segment's record count change with every run, so they stay out of metadata; the tools and the trigger report them.
