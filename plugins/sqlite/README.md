The SQLite plugin catalogues the tables and views of a SQLite database file, with lineage from foreign keys. The file is opened read-only and needs no cgo. Turso and libSQL files use the SQLite on-disk format, so a local copy of one works the same way. `path` can be a local file, an S3 object or a file in a Git repository, which is downloaded for the run and removed afterwards.

Tables are identified in their MRN by the file name without its extension and the table name, for example `mrn://asset/table/sqlite/app.orders`. The identity is tied to the file name, so set `zone` when several machines hold their own copy of the same file name and you want them kept apart or shared deliberately. The name is one you choose, not a cloud availability zone.

With `discover_foreign_keys` on, the default, each table's metadata lists its foreign keys under `foreign_keys`: the columns of each key, and the table and columns it references. A table with more than 50 keys lists the first 50 and gives the total as `foreign_key_count`.

## Querying

Marmot can run read-only SQL against the file. Only a single `SELECT`, `WITH`, `VALUES` or `TABLE` statement is accepted, and `ATTACH`, `DETACH`, `PRAGMA`, `VACUUM` and `load_extension` are refused. The real boundary is the connection itself, opened with `mode=ro` and `PRAGMA query_only=ON`, so SQLite refuses to write to the file at all.

The tables a statement reads are found from its compiled bytecode, so a grant on a catalogued table applies to queries too; a query over a view is granted against the view's base tables. A statement that calls a table-valued function such as `pragma_table_info` or `json_each` can read tables the bytecode never names, so it needs a grant on the whole source. So does one that reads `sqlite_master` or another of SQLite's own tables, which show how every table is defined.
