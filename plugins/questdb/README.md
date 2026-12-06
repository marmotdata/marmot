The QuestDB plugin catalogues the tables, views and materialized views of a QuestDB instance, with each table's designated timestamp, partitioning, WAL, deduplication and TTL settings, its column types as QuestDB names them, row counts, sizes on disk and partition counts. Views are linked to the tables they read.

It connects over the PostgreSQL wire protocol, port 8812 by default, and reads QuestDB's own table functions (`tables()`, `table_columns()`, `table_partitions()`, `views()`, `materialized_views()`), since QuestDB's `pg_catalog` is minimal. QuestDB has a single database and no schemas, so no Database asset is created and objects are named by their bare name.

## Required permissions

QuestDB open source has a single login, `admin` with password `quest` by default, and no per-table permissions. On QuestDB Enterprise, use a user that can `SELECT` from the tables to discover; see QuestDB's access control documentation for the exact grants.
