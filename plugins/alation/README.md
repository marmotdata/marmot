The Alation plugin imports what teams have curated in an Alation Data Catalog: the schemas, tables, views and columns of its data sources with their titles, descriptions, stewards, trust flags and custom fields, the documents of its document hubs with their text as documentation, its glossaries and terms, and the reports of its BI servers. A term becomes a glossary term under its glossary, related to the terms and linked to the assets its object set fields name.

Lineage comes from Alation's dataflows: each dataflow becomes a process with `FEEDS` edges from what it reads and `PRODUCES` edges to what it writes, and column lineage rides on a `DEPENDS_ON` edge between the tables.

## Before you start

For a refresh token, the Alation user creates one under **Authentication** in their profile and gives it with their numeric user ID; the plugin exchanges it for an API access token on every run. For OAuth client credentials, which Alation Cloud Service offers, an admin registers an OAuth client application under **Admin Settings** > **Authorization** and picks the role its system user runs as.

The Viewer role can read everything the plugin imports except BI reports, which Alation lets only the Server Admin role read. That role sees more than everyone may, so leave BI reports out if everyone who can view assets in Marmot must not see them all. The plugin reads only the data sources, documents and terms the user or client can see. Everyone who can view assets in Marmot sees what the plugin catalogues.

## Who may see the texts

What the plugin reads of a document does not say who may see it, so search and assistants do not read those texts, and the asset's `text_closed_reason` says what opens them. People still see them in Marmot. An asset with a closed text gets no description made from it. Use an account that sees only what everyone may, then turn on `include_limited`.

## Naming

Alation describes systems that Marmot often catalogues itself, so a table under a data source of such a system is named the way that system's plugin names it, and both merge into one asset. The data source's database type picks the technology, and the database comes from the schema name, which Alation writes as `database.schema` for Snowflake, SQL Server, BigQuery and Databricks, or else from the data source's database name. A table `ORDERS` in the schema `ANALYTICS.RAW` of a Snowflake data source becomes `mrn://asset/table/snowflake/analytics.raw.orders`, and a table `orders` in the schema `public` of a PostgreSQL data source whose database is `shop` becomes `mrn://asset/table/postgresql/shop.public.orders`. Databricks tables land on the Unity Catalog plugin's assets. Tables of other technologies, documents, dataflows and BI reports stay under Alation, named by their Alation key or ID.

Map each data source's host, or its ID, to the zone of the pipeline that catalogues the same system in `system_zones`, so Alation's objects land on that pipeline's assets. Without an entry an object carries its data source's address, which Marmot matches to the zone of a pipeline that connected to it.

Turn on `attach_only` when every system Alation describes already has its own pipeline and Alation should only add its stewards, trust flags and glossary links to those assets.

## Limits

Stewards are recorded by display name only: a name that is an email address is left out, and no user ID, email or other people field is read into Marmot. Custom fields whose name or value suggests a credential are left out. Schema curation is kept only for technologies whose own plugin catalogues schemas or groups tables by schema, such as Snowflake, MySQL and BigQuery. Lineage drawn in Alation without a dataflow is not imported, and BI reports are not merged with the BI tools' own plugins, because Alation does not carry the names those plugins use.
