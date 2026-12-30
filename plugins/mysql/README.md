The MySQL plugin catalogues the databases and tables of a MySQL server, with columns, row counts and lineage from foreign keys.

Each table and view lists its columns in order with `column_name`, `data_type` (the full type), `is_nullable` and `is_primary_key`, plus `column_default`, `comment` and `generated` (`virtual` or `stored`) when they apply; set `include_columns: false` to leave them out.

Tables and views are identified in their MRN by `database.table`, for example `mrn://asset/table/mysql/shop.orders`. Set `zone` to a short name such as `prod-eu` when you run two servers of the same kind, and it becomes part of every MRN. The name is one you choose, not a cloud availability zone.

With `discover_foreign_keys` on, the default, each table's metadata lists its foreign keys under `foreign_keys`: the columns of each key, and the table and columns it references. A table in another database is written `database.table`. A table with more than 50 keys lists the first 50 by name and gives the total as `foreign_key_count`.

## Required permissions

The user needs read access to the information schema:

```sql
CREATE USER 'marmot_reader'@'%' IDENTIFIED BY 'your-password';
GRANT SELECT ON your_database.* TO 'marmot_reader'@'%';
GRANT SELECT ON information_schema.* TO 'marmot_reader'@'%';
```

MySQL shows a view's SQL only to a user with `SHOW VIEW`. Without it a view is catalogued with neither its SQL nor its lineage, and if the grant is taken away later, Marmot keeps the links it had. To have both:

```sql
GRANT SHOW VIEW ON your_database.* TO 'marmot_reader'@'%';
```

SQL that shows a password, a token or a decryption key in one of the usual forms is left out.

## Querying

Marmot can run read-only SQL against this source. Each statement runs alone in a `START TRANSACTION READ ONLY` transaction that is always rolled back. The plugin refuses anything that is not a read, along with `INTO OUTFILE`, `INTO DUMPFILE`, `FOR SHARE`, `LOCK IN SHARE MODE`, any use of a user variable (`@name`) and functions that read files, wait, lock or reach another server, such as `LOAD_FILE` and `SLEEP`. It never reuses an idle connection, so one caller's session state cannot reach another.

Before a statement runs, MySQL prepares it, which runs no part of it, and Marmot reads the tables from the optimizer trace, so a grant on a catalogued table applies to queries too. A statement that calls a stored function or one the plugin does not know, or a `SHOW` or `DESCRIBE`, needs a grant on the whole source. So does one on a `MERGE` or `FEDERATED` table, and one on a view, unless the view has `SQL SECURITY INVOKER` and `marmot_reader` has `SHOW VIEW` on it and `SELECT` on the tables under it. The connecting user's own privileges are the real boundary on what can be read: give `marmot_reader` only `SELECT`.

## Sign in with Marmot's identity

On Amazon RDS and Aurora and on Cloud SQL, the pipeline can sign in without a password. Marmot exchanges the pipeline's identity token for the cloud's credentials and makes a short-lived database password from them for each connection, sent as cleartext inside TLS as both clouds require. `tls` false or preferred becomes skip-verify; set true when the server's certificate authority is trusted.

| Where | Settings | The database user |
|---|---|---|
| Amazon RDS, Aurora | `aws.role_arn`, `aws.region` | `CREATE USER 'marmot_reader' IDENTIFIED WITH AWSAuthenticationPlugin AS 'RDS' REQUIRE SSL;`, and the role allowed `rds-db:connect` |
| Cloud SQL | `gcp.workload_identity_provider`, `gcp.service_account` | The service account added as an IAM user, with `roles/cloudsql.instanceUser`; `user` is its email up to the `@` |

The Connect step shows the steps for the chosen cloud with your pipeline's values filled in. Grant the user the read access above.
