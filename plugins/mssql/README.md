The SQL Server plugin discovers databases, tables, views, stored procedures and functions from Microsoft SQL Server, Azure SQL Database and Azure SQL Edge instances.

It uses the pure-Go `github.com/microsoft/go-mssqldb` driver, so it needs no cgo and no ODBC driver on the host. SQL authentication works with a plain login, and Windows authentication works by giving the login as `DOMAIN\user`.

## Databases

A SQL Server session is bound to a single database, so the plugin opens one connection per database. By default it discovers every database the login can open, minus `master`, `model`, `msdb` and `tempdb`. Set `database` to discover just one.

Because one instance holds many databases and two of them can hold the same schema and object name, tables, views and routines are identified in their MRN by `database.schema.object`, while the asset name is the object's own name. Set `zone` to a short name such as `prod-eu` when you run two servers of the same kind, and it becomes part of every MRN. The name is one you choose, not a cloud availability zone.

## Encryption

`encrypt: true` requires an encrypted connection. A default SQL Server install presents a self-signed certificate, which fails verification, so pair it with `trust_server_certificate: true` or install a certificate the client trusts. `encrypt: false` turns encryption off entirely.

## Comments

SQL Server has no `COMMENT ON`, so descriptions come from `MS_Description` extended properties on schemas, tables, views and columns. Objects without one have no description.

## Query history

Query history is not read. Usage-based lineage would need the plan cache or Query Store, which are per-database, expensive to scan and often disabled. Lineage comes from foreign keys and view definitions instead.

## Sign in with Marmot's identity

On Azure SQL Database and Azure SQL Managed Instance, the pipeline can sign in without a login. Marmot presents the pipeline's identity token to Microsoft Entra ID as an app registration or user-assigned managed identity, and signs in to the database with the Entra ID token it gets back, always encrypted. Set `azure.tenant_id` and `azure.client_id`, leave `user` and `password` empty, and in each database run `CREATE USER [<identity-name>] FROM EXTERNAL PROVIDER;` with read access.
