The Azure Data Factory plugin catalogs data factories through the Azure Resource Manager REST API. It reads each factory's pipelines, datasets, linked services, data flows and triggers. It links the tables and containers that Copy activities and data flows read and write to the pipelines and data flows that move them.

Each run lists the factories in the resource groups set in `resource_groups`, or in the whole subscription when that is empty, and keeps only the names in `factories` when it is set. A request Azure refuses fails the run, so a partial read never removes what the catalog holds.

## What it catalogs

| Asset type | MRN | Lineage |
|---|---|---|
| Factory | `mrn://asset/factory/azure-data-factory/<factory>` | CONTAINS each item in it |
| Pipeline | `mrn://asset/pipeline/azure-data-factory/<factory>.<pipeline>` | What its Copy and Lookup activities read FEEDS it; it PRODUCES what its Copy activities write; it DEPENDS_ON the data flows and pipelines it runs |
| Dataset | `mrn://asset/dataset/azure-data-factory/<factory>.<dataset>` | Stands in for its data in lineage when the plugin cannot name the table or container |
| Linked Service | `mrn://asset/linked-service/azure-data-factory/<factory>.<linked-service>` | None beyond the factory |
| Data Flow | `mrn://asset/data-flow/azure-data-factory/<factory>.<data-flow>` | Its sources FEED it; it PRODUCES its sinks |
| Trigger | `mrn://asset/trigger/azure-data-factory/<factory>.<trigger>` | It DEPENDS_ON the pipelines it runs |

Factory names are unique across Azure, so the factory name, in lower case, starts every MRN. Set `zone` when you want to tell several Marmot pipelines over the same factories apart.

A pipeline keeps its activity names and types, its parameters with their types, its folder and a link to Azure Data Factory Studio. A dataset keeps its type, its linked service, the table or path it names and the columns it declares. A data flow keeps its sources, sinks and transformations and its script as its query. A trigger keeps its type, whether it is started and its schedule.

A linked service keeps where it connects: server, port, database, endpoint URL, Snowflake account and warehouse, Databricks workspace and the authentication type. It never keeps a password, key, token, secret or connection string. From a plain connection string the plugin reads only the server and database. Secure strings and Key Vault references are never read.

## Lineage to other systems

A Copy activity's inputs and outputs, a Lookup activity's dataset and a data flow's sources and sinks are datasets. The plugin names the data a dataset points at the way that system's own Marmot plugin does, from the linked service's type:

| Linked service | Lineage MRN |
|---|---|
| Azure SQL Database, SQL Server, Azure SQL Managed Instance, Azure Synapse dedicated SQL pool | `mrn://asset/table/sql-server/<database>.<schema>.<table>` |
| Snowflake | `mrn://asset/table/snowflake/<database>.<schema>.<table>` |
| Azure Databricks Delta Lake | `mrn://asset/table/unity-catalog/<catalog>.<schema>.<table>` |
| Azure Database for PostgreSQL, PostgreSQL | `mrn://asset/table/postgresql/<database>.<schema>.<table>` |
| Azure Database for MySQL, MySQL | `mrn://asset/table/mysql/<database>.<table>` |
| Azure Blob Storage, Azure Data Lake Storage Gen2 | `mrn://asset/container/azureblob/<container>` |
| Amazon S3 | `mrn://asset/bucket/s3/<bucket>` |
| Google Cloud Storage | `mrn://asset/bucket/gcs/<bucket>` |
| Google BigQuery | `mrn://asset/table/bigquery/<project>.<dataset>.<table>` |

A Databricks Delta Lake dataset names a database and a table. A database written as `<catalog>.<schema>` is read that way; any other database is a schema in `hive_metastore`.

An edge to a server-based system carries the server's host and port as a hint, and an edge to a container carries its storage account's Blob Storage endpoint. Marmot puts the edge in the zone that owns that address. To name the zone outright, map the linked service in `linked_service_zones`, by its name or as `<factory>/<linked-service>`:

```yaml
linked_service_zones:
  ls_sales_sql: sql-prod
  sales-adf/ls_snowflake: snowflake-eu
```

A table or path that is a dataset parameter is read from the value the activity passes, or else from the parameter's default. A value only known at run time, such as a pipeline parameter or a function, cannot be named. In that case, and for a linked service type not listed here, the dataset asset itself takes the edge. Deactivated activities add no lineage.

## Sign in

Create an app registration in Microsoft Entra ID, or use a user-assigned managed identity, and give it the Reader role on the factories, or on their resource groups, for discovery. Tools that run pipelines or start and stop triggers need Data Factory Contributor. Then sign in in one of these ways:

| Sign-in | Settings |
|---|---|
| Marmot's identity | `tenant_id` and `client_id`. Add a federated credential to the app registration or managed identity that trusts Marmot's issuer; the Connect step shows it with your pipeline's values filled in. No secret is stored |
| Client secret | `tenant_id`, `client_id` and `client_secret` |

Set `subscription_id` to the subscription that holds the factories.

## Tools

On a runner that allows tools, the plugin offers typed tools for pipeline runs and triggers. Writes reach only the factories listed in `tools.factories` as `<resource-group>/<factory>`, and each one runs only against the state its plan saw.

| Tool | What it does | Risk |
|---|---|---|
| `get_pipeline_run` | Reads one pipeline run | Read |
| `list_pipeline_runs` | Reads a pipeline's recent runs | Read |
| `list_activity_runs` | Reads the activity runs of a pipeline run, without their inputs and outputs | Read |
| `run_pipeline` | Runs a pipeline with parameters checked against the types it declares; refused when the pipeline was published again after the plan | Costly, cannot be undone |
| `cancel_pipeline_run` | Cancels a queued or running pipeline run, and optionally the runs it started | Costly, cannot be undone |
| `stop_trigger` | Stops a started trigger | Bounded, undone by starting it |
| `start_trigger` | Starts a stopped trigger | Bounded, undone by stopping it |

`run_pipeline` takes its parameters as one JSON object. A name the pipeline does not declare, a value of the wrong type or a parameter with no default left out is refused before anything runs. SecureString values are masked in the plan. Run reads leave out run parameters, which may hold secure values. Every call carries the task run in its user agent, which the Azure activity log records.

The `pipeline_run_failed` trigger polls the runs of the factories a runner's policy names and reports each pipeline run that fails after the watch starts.
