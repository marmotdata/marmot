The Hive plugin connects to HiveServer2 over its Thrift protocol (binary or HTTP transport) and catalogues databases, tables, views and materialised views. It records columns with their Hive types and comments, partition and bucket layout, storage formats, table statistics and view queries, and draws lineage from foreign key constraints.

Each table's metadata lists its foreign keys under `foreign_keys`: the columns of each key, and the table and columns it references, with the database when it is another one. A table with more than 50 keys lists the first 50 by name and gives the total as `foreign_key_count`.

## Required permissions

The user needs `SELECT` on the databases to discover. Discovery runs `SHOW DATABASES`, `DESCRIBE DATABASE EXTENDED`, `SHOW TABLES`, `SHOW VIEWS`, `SHOW MATERIALIZED VIEWS`, `DESCRIBE FORMATTED`, `SHOW PARTITIONS` and, with `include_ddl`, `SHOW CREATE TABLE`. Data previews run `SELECT * ... LIMIT 20`.

## Limits

- Row counts and sizes come from metastore statistics (`numRows`, `totalSize`), so they are as fresh as the last `ANALYZE TABLE` or stats-collecting write.
- The published binaries are built without Kerberos support and report an error for `auth: KERBEROS`. Kerberos needs a build with the driver's `kerberos` tag and the GSSAPI C library (`go build -tags kerberos .`).
- Hive 4 creates non-ACID tables as external tables (`TRANSLATED_TO_EXTERNAL`), and `object_type` reports what Hive reports.
