The Azure Data Factory plugin catalogues data factories through the Azure Resource Manager REST API: each factory's pipelines, datasets, linked services, data flows and triggers. It links the tables and containers that Copy and Lookup activities and data flows read and write to the pipelines and data flows that move them, and each trigger and pipeline to the pipelines and data flows it runs.

A linked service keeps where it connects, such as its server, database, endpoint or Snowflake account, and how it authenticates. It never keeps a password, key, token, secret or connection string: from a plain connection string the plugin reads only the server and database, and secure strings and Key Vault references are never read. Run reads leave out run parameters and activity inputs and outputs, which may hold secure values.

## Before you start

Create an app registration in Microsoft Entra ID, or use a user-assigned managed identity, and give it the Reader role on the factories or their resource groups for discovery. Tools that run pipelines or start and stop triggers need Data Factory Contributor. To sign in with Marmot's identity, with no secret stored, add a federated credential that trusts Marmot's issuer to the app registration or managed identity; the form shows it with your pipeline's values filled in.

## Naming

Factory names are unique across Azure, so the factory name, in lower case, starts every MRN, for example `mrn://asset/pipeline/azure-data-factory/<factory>.<pipeline>`.

The data a dataset points at is named the way that system's own plugin names it, from the linked service's type: SQL Server tables for Azure SQL Database, SQL Server, Azure SQL Managed Instance and Synapse dedicated SQL pools, and Snowflake, Unity Catalog, PostgreSQL, MySQL and BigQuery tables, Azure Blob Storage containers (Data Lake Storage Gen2 too), S3 buckets and GCS buckets. A Databricks Delta Lake database written as `<catalog>.<schema>` is read that way; any other database is a schema in `hive_metastore`.

An edge to a server carries its host and port, and an edge to a container its storage account's Blob Storage endpoint, so Marmot can pick the zone that owns that address; `linked_service_zones` names the zone outright.

## Limits

A table or path that is a dataset parameter is read from the value the activity passes, or else from the parameter's default. A value known only at run time, such as a pipeline parameter or a function, cannot be named; then, and for any other linked service type, the dataset asset takes the edge. Deactivated activities add no lineage. A request Azure refuses fails the run, so a partial read never removes what the catalog holds.
