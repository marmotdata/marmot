The RisingWave plugin catalogues every database a RisingWave cluster holds: tables, materialized views with their SQL, views, indexes, sources, sinks and user-defined functions, with their columns. Lineage follows RisingWave's own dependency catalog, so each materialized view, view, index and sink depends on the tables, views and sources it reads. Sources and connector tables are fed by the Kafka topic or database table they read, and each sink produces the topic, table, bucket or index it writes.

## Supported versions

RisingWave 3.1 or later.

## Required permissions

RisingWave shows a sink, and the connector settings of sources and sinks, only to its owner and to superusers, so catalogue with a superuser or with the user that owns the streaming objects. Data queries and previews also need `SELECT` on what they read:

```sql
CREATE USER marmot WITH PASSWORD '...';
GRANT SELECT ON ALL TABLES IN SCHEMA public TO marmot;
GRANT SELECT ON ALL MATERIALIZED VIEWS IN SCHEMA public TO marmot;
```

If people query this source, give those queries a source of their own that signs in as a user with only the `SELECT` grants above, not as a superuser, because its privileges are the real boundary on what a query can do.

Pausing and resuming a source needs a user that may alter it, and cancelling a job one that owns it. Tools change only the sources and schemas listed under `tools`.

## Naming

Objects are named `database.schema.object`, for example `mrn://asset/materialized-view/risingwave/dev.shop.order_totals`, and functions add their argument types, as in `dev.shop.add_tax(numeric)`.

External objects take the names their own plugins give them. A Kafka topic is named by the topic, PostgreSQL tables (the postgres sink, JDBC and postgres-cdc) by `database.schema.table`, MySQL tables by `database.table`, Iceberg tables by namespace and table, ClickHouse tables by `database.table`, Elasticsearch and OpenSearch indexes by the index and Snowflake tables (the `snowflake_v2` sink) by `database.schema.table`. The older `snowflake` sink names no table, so it produces the S3 bucket it stages files in. A sink into a RisingWave table produces that table.

When a connector names a host, the edge carries it for Marmot to resolve to the zone of the plugin that catalogues it. When RisingWave reaches a system under another address than Marmot's pipeline does, map it with `connector_zones`, keyed by `host:port`, or by provider name for systems without a host such as Snowflake.

## Which database queries run in

A query reads one database, while the pipeline catalogues every database the user can reach. Without **Query database**, queries run in `dev` while it holds a table, view or source. When `dev` holds none, they run in **Database** if you set that to another one, else in the only database that holds any. When several do, they run in `dev` until you set **Query database**.

## Limits

RisingWave keeps every connector setting, passwords included, in plain text in its catalog. The plugin records only settings that say where data goes, strips credentials from URLs and never stores the SQL of a source or sink. A data query that reads RisingWave's own catalog needs access to the whole source. So does one that calls a function the plugin does not know, or one somebody made in a language other than SQL. Functions that wait, stop other sessions, read files or reach another server, such as `pg_sleep`, `file_scan` and `postgres_query`, are refused.

The sink failure trigger reads RisingWave's event log, which keeps only recent events. RisingWave logs no event for a failing source, so sources are not watched.
