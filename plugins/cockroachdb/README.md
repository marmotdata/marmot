The CockroachDB plugin connects over the PostgreSQL wire protocol and catalogues every database in a cluster, except `system`, with its tables, views and materialized views. It records columns (with computed column expressions and comments), row counts, table sizes, partitioning and foreign keys, and adds a lineage edge from every table a view reads to the view.

Tables and views are named `database.schema.table`, since one cluster holds many databases. Hidden columns CockroachDB adds on its own (the `rowid` of a table without a primary key, the shard column of a hash-sharded index) are left out.

With `discover_foreign_keys` on, the default, each table's metadata lists its foreign keys under `foreign_keys`: the columns of each key, and the table and columns it references. A table with more than 50 keys lists the first 50 by name and gives the total as `foreign_key_count`.

## Required permissions

The user needs to connect to each database and read its tables:

```sql
CREATE USER marmot_reader WITH PASSWORD 'your-password';
GRANT CONNECT ON DATABASE your_db TO marmot_reader;
GRANT USAGE ON SCHEMA your_db.public TO marmot_reader;
GRANT SELECT ON ALL TABLES IN SCHEMA your_db.public TO marmot_reader;
```

Table sizes come from span statistics, which need one extra system privilege. Without it the plugin logs a warning and skips sizes:

```sql
GRANT SYSTEM VIEWACTIVITYREDACTED TO marmot_reader;
```

On secure clusters, use `verify-full` with the cluster's CA certificate, and a client certificate and key for certificate authentication.

## Data queries

Marmot can run read-only SQL against this source. Anything that is not a `SELECT`, `WITH`, `VALUES` or `TABLE` statement is refused before it reaches CockroachDB. The rest runs inside a read-only transaction, one statement per call, with `autocommit_before_ddl` turned off so DDL cannot escape the transaction. The plan is also checked for a nested write, such as a data-modifying CTE or `SELECT * FROM [INSERT ... RETURNING ...]`. Calls to `set_config`, `setval`, `setseed` and some `crdb_internal` functions are refused, because on CockroachDB some session changes survive a rollback, and each pooled connection is reset before reuse.

Queries run in **Query Database**, or else in **Database**, when you set either. When the pipeline reads every database in the cluster, each query runs in the database that holds the tables it names. When databases have tables of the same name, write the database too, as in `billing.public.orders`. A name alone then means the table in `defaultdb`, where that has one. When you serve the plugin from outside Marmot, queries still run in one database, so set **Query Database** there.

Each scanned table is matched to its asset in that database's catalog. A table name found in more than one schema, a table in another database, or a call to a user-defined function makes the plan incomplete, and the statement then needs a grant on the whole source.

The user's own privileges are the real boundary on what a query can read, so grant `SELECT` only on the schemas it should query.

CockroachDB Cloud can bill by use. After each run, Marmot counts what the tables of a source that answers queries hold, which is use too. To avoid that cost, turn off **Let Marmot count what the tables hold** in the pipeline.
