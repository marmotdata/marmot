The PostgreSQL plugin discovers databases, schemas, and tables from PostgreSQL instances. It captures column information, table metrics, and foreign key relationships for lineage.

With `discover_foreign_keys` on, the default, each table's metadata lists its foreign keys under `foreign_keys`: the columns of each key, and the table and columns it references. A table with more than 50 keys lists the first 50 by name and gives the total as `foreign_key_count`.

A column with an enum type, or with a validated constraint such as `CHECK (status IN ('open', 'paid'))`, lists the values it may hold under `allowed_values` in the schema. Lists of more than 100 values are left out, and so are the constraints of foreign tables, of tables with a foreign partition and of columns whose collation ignores case.

A partitioned table is a table with its columns, its keys and what it is partitioned by in `partition_key`. Its row count and size are those of all its partitions together. Each partition is a table of its own as well, which the partitioned table contains.

With `check_tables` on, Marmot reads how often PostgreSQL scanned each table from `pg_stat_user_tables` and counts the most used ones first. It needs no extension and no further privilege. Where `track_counts` is off, it counts the tables in the order it does for other sources.

A view or materialized view has its SQL, as PostgreSQL words it. SQL that shows a password, a token or a decryption key in one of the usual forms, as a view over `dblink` can, is left out. Keep secrets out of views all the same, since PostgreSQL shows their SQL to every login.

Tables and views are identified in their MRN by `database.schema.object`, for example `mrn://asset/table/postgresql/shop.public.orders`. Set `zone` to a short name such as `prod-eu` when you run two servers of the same kind, and it becomes part of every MRN. The name is one you choose, not a cloud availability zone.

Assets carry no `created` time, because PostgreSQL does not record when a database, table or view was created. Earlier versions put the time of the scan there, which rewrote every asset on every run.

Sizes are recorded as the `asset.size_bytes` statistic, for databases and tables, rather than as `size` metadata, because PostgreSQL's reported sizes move between runs even when nothing has changed. Statistics are collected while `enable_metrics` is on, the default.

## Required permissions

The user needs read access to the information schema:

```sql
GRANT CONNECT ON DATABASE your_db TO marmot_reader;
GRANT USAGE ON SCHEMA public TO marmot_reader;
GRANT SELECT ON ALL TABLES IN SCHEMA public TO marmot_reader;
```

Repeat the grants in every database whose tables you want. A database that the user may not connect to is listed without tables. When a database can't be read for another reason, such as too many connections, the run names it in a warning and Marmot keeps the tables it had from there. The same goes for the links of a view whose SQL takes longer than 10 seconds to read, and for the ones left when the run reaches its limit of 10 minutes.

The statistics reads and the schema watch need nothing more, since the catalog and the statistics views are open to every user. Writing comments back is different: PostgreSQL lets only a table's owner set its comments, so the user needs membership in the role that owns the tables, and the tables must be listed in the tools settings too. To keep the user that catalogues read-only, give tools a source of their own that signs in as a user like this:

```sql
CREATE ROLE marmot_writer LOGIN PASSWORD '...';
GRANT app_owner TO marmot_writer;
```

## Which database queries run in

A PostgreSQL connection reads one database, while the pipeline catalogues every database on the server. Without **Query Database**, each query runs in the database that holds the tables it names. When databases have tables of the same name, write the database too, as in `billing.public.orders`. A name alone then means the table in `postgres`, where that has one.

One query can't join tables of two databases. To keep queries to one database, set **Query Database**. When you serve the plugin from outside Marmot, queries still run in one database, so set **Query Database** there.

When Marmot [counts what the tables hold](https://marmotdata.io/docs/what-marmot-works-out), it counts in every database on the server, or only in **Query Database** when you set one.

## Sign in with Marmot's identity

On Amazon RDS and Aurora, Cloud SQL and Azure Database for PostgreSQL, the pipeline can sign in without a password. Marmot exchanges the pipeline's identity token for the cloud's credentials and makes a short-lived database password from them for each connection, always over TLS.

| Where | Settings | The database user |
|---|---|---|
| Amazon RDS, Aurora | `aws.role_arn`, `aws.region` | `CREATE USER marmot_reader; GRANT rds_iam TO marmot_reader;`, and the role allowed `rds-db:connect` |
| Cloud SQL | `gcp.workload_identity_provider`, `gcp.service_account` | The service account added as an IAM user, with `roles/cloudsql.instanceUser`; `user` is its email without `.gserviceaccount.com` |
| Azure | `azure.tenant_id`, `azure.client_id` | `pgaadauth_create_principal('<identity-name>', false, false)`, with `user` set to that name |

The Connect step shows the steps for the chosen cloud with your pipeline's values filled in. Grant the user the read access above.
