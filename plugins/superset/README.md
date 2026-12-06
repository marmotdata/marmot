The Superset plugin catalogues the dashboards, charts, datasets and database connections of Apache Superset through its REST API. Dashboards contain their charts, datasets feed the charts that read them, and a dataset is linked to the table it reads, using the identity that database's own Marmot plugin gives the table. Virtual datasets are linked to the tables named after `FROM` and `JOIN` in their SQL.

## Required permissions

Log in with a user that can read dashboards, charts, datasets and databases. The built-in `Gamma` role is enough for dashboards, charts and datasets; reading database connection details (`GET /api/v1/database/{id}/connection`) needs `can_read` on `Database`, which `Alpha` and `Admin` have.

## Table lineage

A dataset is linked to a table only for backends Marmot has a naming rule for: PostgreSQL, MySQL, MariaDB, BigQuery, ClickHouse, SQLite, DuckDB, Athena (as Glue), Snowflake, Redshift, SQL Server, CockroachDB, Oracle, Druid, Trino and Databricks. Tables use their own plugin's name, such as `<database>.<schema>.<table>` for PostgreSQL, and the connection's host and port go along as a hint so Marmot picks the right zone. The edge appears once that database has been catalogued by its own plugin.

Dashboards, charts and databases are named by their titles, and a dataset by its schema and table, for example `mrn://asset/data-model-object/superset/public.orders`. Set `zone` when you catalogue more than one Superset.
