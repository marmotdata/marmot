The MariaDB plugin catalogues a database's tables, views and sequences, with columns (including invisible and generated ones), row and size statistics and foreign keys. A view is linked to the tables it reads.

Objects are identified in their MRN by `database.name`, for example `mrn://asset/table/mariadb/shop.orders`. Set `zone` to a short name such as `prod-eu` when you run two servers of the same kind, and it becomes part of every MRN. The name is one you choose, not a cloud availability zone.

With `discover_foreign_keys` on, the default, each table's metadata lists its foreign keys under `foreign_keys`: the columns of each key, and the table and columns it references. A table in another database is written `database.table`. A table with more than 50 keys lists the first 50 by name and gives the total as `foreign_key_count`.

## Required permissions

The user needs read access to the database and the information schema, and `SHOW VIEW` to read view definitions:

```sql
CREATE USER 'marmot_reader'@'%' IDENTIFIED BY 'your-password';
GRANT SELECT, SHOW VIEW ON your_database.* TO 'marmot_reader'@'%';
```

## Queries

Marmot can run read-only queries against the server. Only a plain `SELECT`, `WITH` or `VALUES` is accepted; `FOR UPDATE`, `LOCK IN SHARE MODE`, `INTO OUTFILE`/`DUMPFILE`, user variables and functions that read files, wait, lock or reach another server, such as `LOAD_FILE` and `SLEEP`, are refused. Each query runs on a fresh connection inside a read-only transaction that is always rolled back, with multiple statements off.

Queries run as the same account discovery uses, so its privileges are the real boundary. If people should not query everything that account can see, give Marmot a narrower account. Before a statement runs, MariaDB prepares it, which runs no part of it, and Marmot reads the tables from the optimizer trace. Where that does not show every table, the query needs access to the whole source. This is so for a statement that calls a stored function or one the plugin does not know, reads another database, or reads a table with `FOR SYSTEM_TIME` or one that shows the rows of others, such as a `MERGE` table. It is also so for a view, unless the view has `SQL SECURITY INVOKER` and the account has `SHOW VIEW` on it and `SELECT` on the tables under it.

## Sign in with Marmot's identity

On Amazon RDS for MariaDB, the pipeline can sign in without a password. Marmot exchanges the pipeline's identity token for an IAM role's credentials and makes an RDS authentication token from them for each connection, over TLS. Set `aws.role_arn` and `aws.region`, allow the role `rds-db:connect`, and create the user:

```sql
CREATE USER 'marmot_reader' IDENTIFIED WITH AWSAuthenticationPlugin AS 'RDS' REQUIRE SSL;
```

Then grant it the read access above. Set `tls` to true when the server's certificate authority is trusted; otherwise the certificate is not verified.
