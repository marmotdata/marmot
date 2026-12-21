The DataHub plugin imports a DataHub catalog, with its glossary and the lineage between entities, so you can move to Marmot without losing what has been catalogued there. It imports datasets, containers, dashboards and charts, data flows and data jobs, ML models and glossary term groups and terms, with schema fields, descriptions, tags, glossary terms, owners and domain. A term's related terms, the ones it inherits from, contains or relates to in DataHub, are linked both ways in Marmot; links are only added, never removed. Lineage between imported entities comes from their upstream relationships in DataHub, with column lineage from DataHub's fine-grained lineage, and each container, data flow or dashboard contains the entities directly inside it.

The plugin reads DataHub's GraphQL API and only ever sends queries; it never writes to DataHub. A description someone edited in DataHub wins over the ingested one, as it does in DataHub itself.

## Before you start

Create a personal access token in DataHub under **Settings → Access Tokens**; it needs to read the entities you want to import. When you point the plugin at GMS rather than the frontend, set the UI URL to DataHub's web address, so links back to DataHub work.

## Naming

Each entity is catalogued as the technology it belongs to, named exactly as Marmot's own plugin for it would name it, so a later native run enriches the imported asset instead of creating a copy. DataHub's `urn:li:dataset:(urn:li:dataPlatform:snowflake,analytics.public.orders,PROD)` becomes `mrn://asset/table/snowflake/analytics.public.orders`. This covers Snowflake, Redshift, PostgreSQL, BigQuery, MySQL, Hive, Glue, Databricks (as Unity Catalog), Kafka, S3, GCS, Looker, Tableau, Power BI, dbt and Airflow, for datasets, dashboards, charts and containers alike. A platform instance is removed from the front of a name, as Marmot's plugins have no instance in their names.

A dbt source is the warehouse table it reads, so it is not imported on its own: its lineage lands on that table. Marmot's S3 and GCS plugins catalogue only buckets, so an S3 or GCS dataset lands on its bucket unless you import object paths. An entity whose platform has no Marmot plugin, or whose kind that plugin does not catalogue, keeps the provider `DataHub` with the platform first in its name, for example `mrn://asset/table/datahub/teradata.sales.orders`.

DataHub records an environment, such as `PROD`, on datasets, data flows, data jobs and ML models, and containers record one in their properties. Map each environment to the zone its native plugin uses with `env_zones`; entities with no environment, such as dashboards, use the `zone` setting.

## Moving off DataHub

Run the plugin on a schedule for as long as the move takes. Each run brings across what changed, and anything written in Marmot survives: edited descriptions, and tags, owners and glossary terms added in Marmot, are kept. When a native pipeline catalogues the same system, it takes over the imported assets because they share an MRN. When you are done, stop scheduling the import and the imported assets stay as they are. Do not use `marmot ingest --destroy`: it deletes every asset the pipeline ever created, including ones another pipeline has since taken over.
