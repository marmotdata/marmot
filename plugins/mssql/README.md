The SQL Server plugin catalogues Microsoft SQL Server, Azure SQL Database and Azure SQL Edge. Lineage comes from foreign keys and from the tables each view's definition reads. Query history is not read: the plan cache and Query Store are per database, expensive to scan and often disabled.

No ODBC driver is needed on the host. For Windows authentication, give the login as `DOMAIN\user`.

A session is bound to one database, so the plugin opens one connection per database the login can open. Two databases can hold the same schema and object name, so tables, views and routines are identified in their MRN by `database.schema.object`. Set `zone` to a short name such as `prod-eu` when you run two servers of the same kind, and it becomes part of every MRN. The name is one you choose, not a cloud availability zone.

Descriptions come from `MS_Description` extended properties on schemas, tables, views and columns, since SQL Server has no `COMMENT ON`.

## Required permissions

The login needs a user in each database to discover, with read access and permission to see object definitions:

```sql
CREATE LOGIN marmot_reader WITH PASSWORD = 'your-password';
-- then in each database
CREATE USER marmot_reader FOR LOGIN marmot_reader;
ALTER ROLE db_datareader ADD MEMBER marmot_reader;
GRANT VIEW DEFINITION TO marmot_reader;
```

A default install presents a self-signed certificate, which fails verification with `encrypt` on. Turn on `trust_server_certificate` or install a certificate the client trusts.

## Sign in with Marmot's identity

On Azure SQL Database and Azure SQL Managed Instance, the pipeline can sign in without a login. Marmot presents the pipeline's identity token to Microsoft Entra ID as an app registration or user-assigned managed identity, and signs in with the Entra ID token it gets back, always encrypted. Set `azure.tenant_id` and `azure.client_id`, leave `user` and `password` empty, and in each database run `CREATE USER [<identity-name>] FROM EXTERNAL PROVIDER;` with the grants above.
