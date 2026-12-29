The ServiceNow plugin catalogues the CMDB of a ServiceNow instance: business applications, application services, service offerings, database instances and the databases they hold, servers and clusters. CMDB relationships become lineage, a CI's support group and managing group become its owners, and published knowledge articles become documents, so the services and runbooks behind a system sit next to its data in the catalog.

Operational status and incident counts change all the time, so they are left out. Any failed read, such as a table the user may not read, fails the whole run, so a denied read never wipes metadata or reads as a removal. People appear in tool output by display name only.

## Before you start

Create an integration user with read access to the CMDB tables, `cmdb_rel_ci` and `kb_knowledge`, such as the `cmdb_read` and `knowledge` roles. Tools need write access to `incident` as well, such as the `itil` role. Everyone who can view assets in Marmot sees what the plugin catalogues, and it does not look at who may read a knowledge article, so use an account that sees only what everyone may. To sign in with an OAuth client instead of a password, register an OAuth application in the instance with the client credentials grant, bound to the integration user.

## Naming

Assets are named by `sys_id`, for example `mrn://asset/server/servicenow/<sys_id>`, so renaming a CI keeps everything people added to it. A database CI whose class is a catalog, such as `cmdb_ci_db_mssql_database`, is a database catalog whichever table returns it.

Each relationship type maps to one edge, and types not listed are not sent. Depends on::Used by, Uses::Used by and Connects to::Connected by become a dependency of the parent on the child. Runs on::Runs and Hosted on::Hosts make the host contain the parent, Contains::Contained by and Members::Member of make the parent contain the child, and Sends data to::Receives data from makes the parent feed the child.

A database catalog CI is linked to the database another Marmot pipeline catalogues when exactly one database instance contains it and that instance has an FQDN or IP address. PostgreSQL schemas (`cmdb_ci_postgresql_schema`), MySQL catalogs (`cmdb_ci_db_mysql_catalog`) and SQL Server databases (`cmdb_ci_db_mssql_database`) are linked by the database name and the instance's host and port, 5432, 3306 or 1433 by default, which Marmot resolves to the pipeline that reads that server. Oracle catalogs are not linked, because the Oracle plugin names schemas under a service name the CMDB does not record, and no CMDB class names a Snowflake database with its account.
