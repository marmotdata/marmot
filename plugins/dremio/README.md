The Dremio plugin catalogues a Dremio cluster or a Dremio Cloud project through its REST API: sources, spaces, folders, tables and views, with their columns. Wikis become descriptions, Dremio tags become tags, and each dataset's reflections are listed in its metadata. Each source, space and folder contains what is directly inside it, views link to the datasets they read, and tables link to the assets of the systems behind their sources. A source keeps its connection settings, such as host, port and database, but never its credentials.

## Required permissions

Marmot catalogues what the user it signs in as can see. Where Dremio has access control, on Dremio Software Enterprise and Dremio Cloud, give that user:

- `SELECT` on the sources and spaces to catalogue, which is needed to read views' columns and parents, to preview data and to run queries;
- the privilege to view job history, so the plugin can see which datasets a query read and report the jobs the tools and trigger ask about;
- `ALTER REFLECTION` and `ALTER` on the datasets tools may change, and the privilege to cancel other users' jobs if job cancelling is allowed.

Dremio OSS has no access control: any user sees everything. Dremio Cloud and Dremio Software Enterprise issue personal access tokens under **Account Settings → Personal Access Tokens**; a username and password work on Dremio Software only.

## Naming

Assets are named by their full Dremio path, levels joined by dots, for example `mrn://asset/view/dremio/analytics.marts.revenue`; sources and spaces take their name alone.

A table in a source is fed by the asset the plugin for the system behind it catalogues: PostgreSQL, MySQL, SQL Server, Oracle, Redshift, Snowflake, Hive and Glue tables, Iceberg tables for Nessie, Iceberg REST and Snowflake Open Catalog sources, Unity Catalog tables, S3 and GCS buckets, Azure Storage containers, Elasticsearch indexes and MongoDB collections. Other source types get no link. Where the source's settings name a host, the link carries it, and Marmot puts the link in the zone bound to that host once the other system's own pipeline has run. Where the hosts differ, for example because Dremio reaches the database through a proxy, name the zone in `source_zones`.

## Limits

A data query must be a single `SELECT` or `WITH` statement; statements that change anything, and `EXTERNAL_QUERY`, which passes SQL straight to a source, are refused before they reach Dremio. Dremio has no read-only session, so give the user only read privileges: that is the real boundary. Marmot learns which tables and views a query read from Dremio's job history, and marks what it learned as incomplete when the query read system tables, which are not catalogued. Each query and each statement a tool runs starts with a comment naming who asked, so Dremio's job list shows it.

If a listing or a dataset's read fails, the run fails, so a missing privilege never withdraws the assets it would have read.
