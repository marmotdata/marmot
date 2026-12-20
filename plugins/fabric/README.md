The Microsoft Fabric plugin catalogues the data engineering items of a Fabric tenant through the Fabric REST API: workspaces, lakehouses with their tables and shortcuts, warehouses, SQL analytics endpoints, notebooks, data pipelines, Spark job definitions, eventhouses, KQL databases, eventstreams, mirrored databases and environments. It links them to each other and to the storage and databases they read.

Semantic models, reports, dashboards and dataflows are left to the Power BI plugin. Both plugins name a workspace and a Fabric item the same way, so a tenant catalogued by both shows each workspace and item once, with both plugins as its sources. Give both pipelines the same `zone` for that.

Each run lists the workspaces the app registration can see, or reads only the IDs in `workspaces`. A request Fabric refuses or a listing that fails fails the run, so a partial read never removes what the catalog holds.

## What it catalogs

| Asset type | MRN | Lineage |
|---|---|---|
| Workspace | `mrn://asset/workspace/power-bi/<workspace-id>` | CONTAINS each item in it |
| Lakehouse | `mrn://asset/lakehouse/power-bi/<item-id>` | CONTAINS its tables, FEEDS its SQL analytics endpoint; what a shortcut points at FEEDS it |
| Warehouse | `mrn://asset/warehouse/power-bi/<item-id>` | None beyond the workspace |
| SQL Analytics Endpoint | `mrn://asset/sql-analytics-endpoint/power-bi/<item-id>` | Its lakehouse or mirrored database FEEDS it |
| Notebook, Spark Job Definition, Eventstream, Environment | `mrn://asset/<type>/power-bi/<item-id>` | A data pipeline that runs one DEPENDS_ON-links to it |
| Data Pipeline | `mrn://asset/data-pipeline/power-bi/<item-id>` | DEPENDS_ON-links to the notebooks, Spark job definitions, pipelines, dataflows and semantic models it runs or refreshes |
| Eventhouse | `mrn://asset/eventhouse/power-bi/<item-id>` | CONTAINS its KQL databases |
| KQL Database | `mrn://asset/kql-database/power-bi/<item-id>` | None beyond its eventhouse |
| Mirrored Database | `mrn://asset/mirrored-database/power-bi/<item-id>` | CONTAINS its tables, FEEDS its SQL analytics endpoint |
| Table | `mrn://asset/table/power-bi/<item-id>.<schema>.<table>` | The table a mirrored table copies FEEDS it; the storage a table shortcut points at FEEDS it |

The provider part is `power-bi` because that is where the Power BI plugin already names this tenant's workspaces and items. Items are named by their ID, which survives a rename; the name shown is the item's own.

A table is named by the ID of the item holding it, its schema and its name. That is the table's OneLake path, `Tables/<table>` or `Tables/<schema>/<table>`, with `dbo` for a lakehouse without schemas, which is also how its SQL analytics endpoint shows it. A shortcut to `Tables/orders` in another lakehouse so names the same asset as that lakehouse's `orders` table.

The plugin leaves some things out:

- Fabric's tables listing refuses a schema-enabled lakehouse, so such a lakehouse is catalogued without tables. Warehouse tables need a SQL connection, so warehouses have none either.
- Tables carry no columns: the REST API does not return them.
- Set `include_tables: false` to catalog items without tables, and `include_shortcuts: false` to skip shortcuts.

## Shortcuts and mirrors

A shortcut directly under `Tables` with the name of a listed table feeds that table; any other shortcut feeds its lakehouse. The plugin names the target the way its own plugin does:

| Shortcut target | Upstream MRN |
|---|---|
| OneLake, a table path | `mrn://asset/table/power-bi/<item-id>.<schema>.<table>` |
| OneLake, another path | the item's MRN, when the run catalogued that item |
| ADLS Gen2 or Azure Blob Storage | `mrn://asset/container/azureblob/<container>`, with the account's blob host as a host hint |
| Amazon S3 | `mrn://asset/bucket/s3/<bucket>` |
| Google Cloud Storage | `mrn://asset/bucket/gcs/<bucket>` |

S3-compatible, Dataverse, OneDrive and external data share shortcuts get no edge.

A mirrored database's tables come from its table mirroring status. With `read_definitions` set, the plugin also reads its definition and links each table to the source table it copies:

| Source | Upstream MRN |
|---|---|
| Snowflake | `mrn://asset/table/snowflake/<database>.<schema>.<table>` |
| Azure SQL Database, Azure SQL Managed Instance, SQL Server | `mrn://asset/table/sql-server/<database>.<schema>.<table>`, with the server as a host hint |
| Azure Database for PostgreSQL | `mrn://asset/table/postgresql/<database>.<schema>.<table>`, with the server as a host hint |

The server and, for SQL Server and PostgreSQL, the database come from the Fabric connection the mirror uses, so the app registration needs access to that connection. Other sources get no edge.

## Data pipelines

With `read_definitions` set, the plugin reads each data pipeline's definition and links it to the items its activities run: notebooks, Spark job definitions, other pipelines, dataflows and semantic model refreshes, inside ForEach, If, Switch and Until activities too. The dataflow and semantic model edges name the Power BI plugin's assets. An activity that picks its item with an expression gets no edge, and Copy activities are not read.

Fabric serves item definitions only to the Contributor role or above, so `read_definitions` is off by default.

## Sign in

Create an app registration in Microsoft Entra ID. In the Fabric admin portal under **Developer settings**, allow service principals to use Fabric APIs, for the whole organisation or a security group holding the app registration. Then give the app registration the Viewer role on each workspace to catalog, or Contributor for `read_definitions` and the write tools.

Then sign in in one of these ways:

| Sign-in | Settings |
|---|---|
| Marmot's identity | `tenant_id` and `client_id`. Add a federated credential to the app registration that trusts Marmot's issuer; the Connect step shows it with your pipeline's values filled in. No secret is stored |
| Client secret | `tenant_id`, `client_id` and `client_secret` |
| Connect to Fabric | On a Marmot with a Fabric connection, select **Connect to Fabric** and sign in. Marmot sets `access_token` before each run |

`access_token` also takes an Entra access token for the Fabric API directly.

## Queries

The plugin runs no queries. A warehouse or SQL analytics endpoint is queried over SQL Server's TDS protocol, which the Fabric REST API does not offer.

## Tools

On a runner that allows tools, the plugin offers typed tools for item jobs. Writes reach only the workspaces listed in `tools.workspaces`, and each one runs only against the state its plan saw.

| Tool | What it does | Risk |
|---|---|---|
| `list_job_instances` | Reads an item's recent runs, such as a pipeline's or notebook's | Read |
| `get_job_instance` | Reads one run's status and failure reason | Read |
| `run_item_job` | Runs a data pipeline, notebook or Spark job definition once, with typed parameters; refused while a run is queued or in progress | Costly, cannot be undone |
| `cancel_job_instance` | Cancels a queued or running run | Costly, cannot be undone |
| `refresh_sql_endpoint_metadata` | Syncs a SQL analytics endpoint's metadata with its Delta tables | Bounded, the endpoint does the same by itself |

Run parameters are a JSON object of names to strings, numbers and booleans, at most 16, sent as Text, Integer, Number and Boolean parameters. Every call carries the task run in its user agent. No tool changes an item's definition, data, schedule or permissions.

The `job_failed` trigger polls the data pipelines, notebooks and Spark job definitions in the workspaces a runner's policy names, or only the items it lists, and reports each run that fails after the watch starts.
