The ClickHouse plugin reads databases, tables, views and their columns from ClickHouse's `system.databases`, `system.tables` and `system.columns`, with each table's row count and storage size. Tables are named `database.table`, and each database contains its tables.

Table sizes are recorded as the `asset.size_bytes` statistic while `enable_metrics` is on, the default, and the asset's page shows the last one. They are not metadata, because they move between runs even when nothing else has changed.

## Required permissions

The user needs read access to the system tables, and the `SHOW` grants to see every database:

```sql
GRANT SELECT ON system.databases TO marmot_user;
GRANT SELECT ON system.tables TO marmot_user;
GRANT SELECT ON system.columns TO marmot_user;
GRANT SHOW DATABASES ON *.* TO marmot_user;
GRANT SHOW TABLES ON *.* TO marmot_user;
GRANT SHOW COLUMNS ON *.* TO marmot_user;
```

The user's own grants are the real boundary on what a data query can read. Give the pipeline a dedicated user with the `readonly` settings profile (`readonly` set to 1, not 2), `SELECT` only on the databases it should query and no grants on sources such as `URL`, `S3` or `REMOTE`:

```sql
CREATE USER marmot_reader IDENTIFIED WITH plaintext_password BY 'your-password' SETTINGS PROFILE 'readonly';
GRANT SELECT ON your_database.* TO marmot_reader;
```

## Client certificates

To sign in with a client certificate instead of a password, over HTTPS or native TLS, create a user whose certificate common name matches; ClickHouse takes the user from it:

```sql
CREATE USER marmot_reader IDENTIFIED WITH ssl_certificate CN 'marmot_reader' SETTINGS PROFILE 'readonly';
```

The server must ask for client certificates and trust the CA that signed them, through `caConfig` and a `verificationMode` of `relaxed` or `strict` under `openSSL.server` in its config. When Marmot runs the plugin itself rather than a runner, the certificate, key and CA files must sit under a path an admin added to `plugins.allowed_file_paths`, or Marmot refuses the pipeline.

## Data queries

Only a single `SELECT` or `WITH` statement is accepted, and one that calls a table function reading from outside ClickHouse, such as `url`, `s3`, `file` or `remote`, is refused. Every statement runs with the `readonly` setting; a user whose profile is already read-only at level 1 also refuses the time and row limits Marmot sends, so that profile's own limits apply. Before a statement runs, ClickHouse parses it with `EXPLAIN AST`, which runs no part of it, and the tables it names are looked up in `system.tables`, with views followed to the tables they read, and matched to their assets. A statement whose tables Marmot can't all name needs a grant on the whole source, such as one that calls `dictGet` or a function you created, or reads a `Merge`, `Distributed` or `Buffer` table.

ClickHouse Cloud can bill by use. After each run, Marmot counts what the tables of a source that answers queries hold, which is use too. To avoid that cost, turn off **Let Marmot count what the tables hold** in the pipeline.
