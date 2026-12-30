The SQL Server plugin catalogues Microsoft SQL Server, Azure SQL Database and Azure SQL Edge. Lineage comes from foreign keys, from the tables each view reads and from the tables each stored procedure and function reads and writes, as SQL Server itself records them, including references to other databases on the same server. Query history is not read: the plan cache and Query Store are per database, expensive to scan and often disabled.

No ODBC driver is needed on the host. For Windows authentication, give the login as `DOMAIN\user`.

A session is bound to one database, so the plugin opens one connection per database the login can open. Two databases can hold the same schema and object name, so tables, views and routines are identified in their MRN by `database.schema.object`. Set `zone` to a short name such as `prod-eu` when you run two servers of the same kind, and it becomes part of every MRN. The name is one you choose, not a cloud availability zone.

A database the login can see but not open is listed without its tables. If an earlier run could read it, what that run found stays until the login can open it again. To leave a database out, add it to `exclude_databases`.

Descriptions come from `MS_Description` extended properties on schemas, tables, views and columns, since SQL Server has no `COMMENT ON`.

With `discover_foreign_keys` on, the default, each table's metadata lists its foreign keys under `foreign_keys`: the columns of each key, and the table and columns it references. A table with more than 50 keys lists the first 50 by name and gives the total as `foreign_key_count`.

## Required permissions

The login needs a user in each database to discover, with read access and permission to see object definitions:

```sql
CREATE LOGIN marmot_reader WITH PASSWORD = 'your-password';
-- then in each database
CREATE USER marmot_reader FOR LOGIN marmot_reader;
ALTER ROLE db_datareader ADD MEMBER marmot_reader;
GRANT VIEW DEFINITION TO marmot_reader;
```

Data queries run as a single `SELECT`, planned with `SHOWPLAN_XML` first, so the login that answers them needs `SHOWPLAN` too. Give queries a source of their own that signs in as a login with only read access, since SQL Server has no read-only transaction to fall back on:

```sql
CREATE LOGIN marmot_query WITH PASSWORD = 'your-password';
-- then in each database queries may read
CREATE USER marmot_query FOR LOGIN marmot_query;
ALTER ROLE db_datareader ADD MEMBER marmot_query;
GRANT SHOWPLAN TO marmot_query;
```

SQL Server sends the result of a query that ends in `FOR JSON` or `FOR XML` in pieces of about 2,000 characters. Each piece counts as a row, so raise the row limit if the text is cut off.

A query that calls a built-in function which can show more than its plan names, such as `OBJECT_DEFINITION` or `sys.dm_exec_sql_text`, needs access to the whole source. So does one that sends text to a model, such as `AI_GENERATE_EMBEDDINGS`. Functions that read files, such as `sys.fn_get_audit_file`, are refused.

The activity counters the table and index reads return need `GRANT VIEW SERVER STATE TO marmot_reader` in master. Writing a description back needs `ALTER` on the table, and the table listed in the tools settings.

The index read and the schema watch need SQL Server 2017 or later.

A default install presents a self-signed certificate, which fails verification with `encrypt` on. Turn on `trust_server_certificate` or install a certificate the client trusts.

## Sign in with Marmot's identity

On Azure SQL Database and Azure SQL Managed Instance, the pipeline can sign in without a login. Marmot presents the pipeline's identity token to Microsoft Entra ID as an app registration or user-assigned managed identity, and signs in with the Entra ID token it gets back, always encrypted. Set `azure.tenant_id` and `azure.client_id`, leave `user` and `password` empty, and in each database run `CREATE USER [<identity-name>] FROM EXTERNAL PROVIDER;` with the grants above.
