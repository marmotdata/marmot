The TimescaleDB plugin catalogues a TimescaleDB server the way the PostgreSQL plugin does, plus what a plain PostgreSQL read cannot see: hypertables and continuous aggregates, with their partitioning dimensions, chunk counts, compression settings and background policies. Lineage comes from foreign keys and view definitions.

TimescaleDB is a PostgreSQL extension, so assets are filed under the `PostgreSQL` provider as `database.schema.object`, byte for byte the identity the PostgreSQL plugin produces. Running both plugins against the same server updates one set of assets rather than creating two. Set `zone` to a short name such as `prod-eu` when you run two servers of the same kind, and it becomes part of every MRN. The name is one you choose, not a cloud availability zone.

Objects in TimescaleDB's internal schemas (`_timescaledb_internal`, `_timescaledb_catalog`, `_timescaledb_config`, `_timescaledb_cache`, `timescaledb_information` and `timescaledb_experimental`) are skipped. They hold chunk tables and catalog views, and one busy hypertable puts thousands of chunks there.

With `check_tables` on, Marmot reads how often TimescaleDB scanned each table and counts the most used ones first. The scans of a hypertable are those of its chunks. TimescaleDB counts reads of a compressed chunk elsewhere, so a hypertable that's mostly compressed looks less used than it is.

With `discover_foreign_keys` on, the default, each table's metadata lists its foreign keys under `foreign_keys`: the columns of each key, and the table and columns it references. A table with more than 50 keys lists the first 50 by name and gives the total as `foreign_key_count`.

Sizes of databases, tables and hypertables are recorded as the `asset.size_bytes` statistic while `include_statistics` is on, the default, and the asset's page shows the last one. They are not metadata, because they move between runs even when nothing else has changed.

## Required permissions

The user needs read access to the catalog and to the tables being described:

```sql
GRANT CONNECT ON DATABASE your_db TO marmot_reader;
GRANT USAGE ON SCHEMA public TO marmot_reader;
GRANT SELECT ON ALL TABLES IN SCHEMA public TO marmot_reader;
```

## Querying

Marmot can run read-only SQL against this source. Each statement is planned with `EXPLAIN`, refused if the plan writes or locks rows, and run alone in a `READ ONLY` transaction. A query over a hypertable or continuous aggregate is planned as a scan of hidden chunk tables, which the plugin maps back to the catalogued asset, so a grant on that asset applies to queries too. The connecting user's own privileges are the real boundary on what can be read: use a dedicated read-only role.

Queries run in **Query Database**, or else in **Database**, when you set either. When the pipeline reads every database on the server, each query runs in the database that holds the tables it names. When databases have tables of the same name, write the database too, as in `metrics.public.readings`. A name alone then means the table in `postgres`, where that has one. One query can't join tables of two databases. When you serve the plugin from outside Marmot, queries still run in one database, so set **Query Database** there.
