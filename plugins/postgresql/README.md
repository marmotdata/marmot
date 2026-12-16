The PostgreSQL plugin discovers databases, schemas, and tables from PostgreSQL instances. It captures column information, table metrics, and foreign key relationships for lineage.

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

## Sign in with Marmot's identity

On Amazon RDS and Aurora, Cloud SQL and Azure Database for PostgreSQL, the pipeline can sign in without a password. Marmot exchanges the pipeline's identity token for the cloud's credentials and makes a short-lived database password from them for each connection, always over TLS.

| Where | Settings | The database user |
|---|---|---|
| Amazon RDS, Aurora | `aws.role_arn`, `aws.region` | `CREATE USER marmot_reader; GRANT rds_iam TO marmot_reader;`, and the role allowed `rds-db:connect` |
| Cloud SQL | `gcp.workload_identity_provider`, `gcp.service_account` | The service account added as an IAM user, with `roles/cloudsql.instanceUser`; `user` is its email without `.gserviceaccount.com` |
| Azure | `azure.tenant_id`, `azure.client_id` | `pgaadauth_create_principal('<identity-name>', false, false)`, with `user` set to that name |

The Connect step shows the steps for the chosen cloud with your pipeline's values filled in. Grant the user the read access above.
