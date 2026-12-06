The ClickHouse plugin reads databases, tables, views and their columns from ClickHouse's `system.databases`, `system.tables` and `system.columns`, with each table's row count and storage size. Tables are named `database.table`.

## Required permissions

The user needs read access to the system tables:

```sql
GRANT SELECT ON system.databases TO marmot_user;
GRANT SELECT ON system.tables TO marmot_user;
GRANT SELECT ON system.columns TO marmot_user;
```

For read-only discovery of every database:

```sql
GRANT SHOW DATABASES ON *.* TO marmot_user;
GRANT SHOW TABLES ON *.* TO marmot_user;
GRANT SHOW COLUMNS ON *.* TO marmot_user;
```

## Data queries

Marmot can run read-only SQL against this source. Anything other than `SELECT` or `WITH` is refused before it reaches ClickHouse, and so is a statement that calls a table function reading from outside ClickHouse (`url`, `s3`, `file`, `remote`, `remoteSecure`, `cluster`, `mysql`, `postgresql`, `odbc`, `jdbc`, `hdfs`, `azureBlobStorage` or `input`). Every statement runs with the `readonly` setting, which ClickHouse enforces server-side, and one statement per call.

Each statement is planned with `EXPLAIN PLAN`, and every MergeTree table it reads is matched to the asset discovery gives that table; views are expanded into the tables behind them. A read the plan cannot name, such as a non-MergeTree engine or a `dictGet` call, needs a grant on the whole source.

The connecting user's own grants are the real boundary on what a query can read. Use a dedicated user with the `readonly` settings profile and `SELECT` only on the databases it should query:

```sql
CREATE USER marmot_reader IDENTIFIED WITH plaintext_password BY 'your-password' SETTINGS PROFILE 'readonly';
GRANT SELECT ON your_database.* TO marmot_reader;
```
