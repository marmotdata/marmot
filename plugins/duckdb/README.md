The DuckDB plugin opens a DuckDB database file, on a local path, in S3 or in a Git repository, and catalogues its schemas, tables, views and foreign keys. A file in S3 or Git is downloaded to a temporary directory for the run and removed afterwards.

Tables are identified in their MRN by the database name, schema and table, for example `mrn://asset/table/duckdb/analytics.main.orders`. The database name is the file name without its extension, as DuckDB names the catalog, so set `zone` when several machines hold their own copy of the same file name and you want them kept apart or shared deliberately. The name is one you choose, not a cloud availability zone.

With `discover_foreign_keys` on, the default, each table's metadata lists its foreign keys under `foreign_keys`: the columns of each key, and the table and columns it references. A table with more than 50 keys lists the first 50 by name and gives the total as `foreign_key_count`.

## Data queries

Marmot can run read-only queries against this source. Each runs on a connection opened with `access_mode=read_only`, which DuckDB enforces: no statement on it can write. `enable_external_access=false` blocks anything that reaches outside the file, such as `read_csv`, `read_parquet`, `glob`, `ATTACH`, `COPY ... TO` and loading extensions, and `lock_configuration=true` stops a statement turning that back on. Only one statement is accepted per call.

Before a statement runs, Marmot reads its tables from DuckDB's parser, which runs no part of it. Where the statement alone does not show every table, the query needs access to the whole source. This is so for a macro, a table function such as `query_table`, `SUMMARIZE` and a `PIVOT` that does not list its values. A view stands for the tables under it. A statement that calls `json_serialize_plan`, or that is longer than 100,000 bytes, does not run.

The account Marmot runs as still needs read access to the file, and nothing more.
