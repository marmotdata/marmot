The Power BI plugin catalogues a Power BI tenant through the read-only admin scanner API. It reads workspaces, semantic models with their tables, columns and measures, reports, dashboards, dataflows and datamarts. It also reads the Fabric items a scan returns, such as lakehouses and warehouses, and links them to the warehouse tables they read.

Each run lists the active workspaces in the tenant, or scans only the IDs in `workspaces`, and asks Power BI to scan them in batches of 100. Power BI queues each scan, and the plugin waits for it for up to `scan_timeout_seconds`. A scan that fails, a request Power BI refuses or a semantic model whose schema Power BI could not read fails the run. A partial read so never removes what the catalog holds.

## What it catalogs

| Asset type | MRN | Lineage |
|---|---|---|
| Workspace | `mrn://asset/workspace/power-bi/<workspace-id>` | CONTAINS each item in it |
| Semantic Model | `mrn://asset/semantic-model/power-bi/<dataset-id>` | CONTAINS its tables; a dataflow, datamart or semantic model it reads FEEDS it |
| Table | `mrn://asset/table/power-bi/<dataset-id>.<table-name>` | The warehouse table its Power Query reads FEEDS it |
| Report | `mrn://asset/report/power-bi/<report-id>` | Its semantic model FEEDS it |
| Dashboard | `mrn://asset/dashboard/power-bi/<dashboard-id>` | The reports and semantic models its tiles show FEED it |
| Dataflow | `mrn://asset/dataflow/power-bi/<dataflow-id>` | The database it reads and the dataflows it builds on FEED it |
| Datamart | `mrn://asset/datamart/power-bi/<datamart-id>` | The same as a dataflow |
| Fabric items | `mrn://asset/<item-type>/power-bi/<item-id>` | None beyond the workspace |

Items are named by their ID, which survives a rename; the name shown is the item's own. Set `zone` when you catalog more than one tenant. A table keeps its columns, with type, format and whether it is hidden, its measures with their DAX under the schema's `measures` key, and its Power Query expression as its query. The date tables Power BI adds by itself (`LocalDateTable_*` and `DateTableTemplate_*`) are left out. Set `include_tables: false` to catalog semantic models without their tables; upstream tables then feed the semantic model.

## Upstream tables

A table's Power Query expression names the table it reads, directly or through a shared expression of the semantic model. The plugin reads the expressions Power BI's navigator writes and names the table the way the warehouse's own plugin does:

| Connector | Upstream MRN |
|---|---|
| `Sql.Database` (SQL Server, Azure SQL, Synapse) | `mrn://asset/table/sql-server/<database>.<schema>.<table>` |
| `PostgreSQL.Database` | `mrn://asset/table/postgresql/<database>.<schema>.<table>` |
| `MySQL.Database` | `mrn://asset/table/mysql/<database>.<table>` |
| `Snowflake.Databases` | `mrn://asset/table/snowflake/<database>.<schema>.<table>` |
| `Databricks.Catalogs` | `mrn://asset/table/unity-catalog/<catalog>.<schema>.<table>` |
| `GoogleBigQuery.Database` | `mrn://asset/table/bigquery/<project>.<dataset>.<table>` |

A SQL Server, PostgreSQL or MySQL edge also names the server, so Marmot puts it in the zone of the pipeline that catalogs that server. A dataflow or datamart has no table expressions in a scan, so it is linked to the SQL Server, PostgreSQL or MySQL database its datasource names. Native queries, other connectors and tables nothing catalogs get no edge.

## Sign in

The scanner API is an admin API. Create an app registration in Microsoft Entra ID with no Power BI API permissions and add it to a security group. In the Fabric admin portal under **Admin API settings**, allow that group in these settings:

- **Service principals can use read-only admin APIs**
- **Enhance admin APIs responses with detailed metadata**
- **Enhance admin APIs responses with DAX and mashup expressions**

Without the last two, scans return no tables or expressions.

Then sign in in one of these ways:

| Sign-in | Settings |
|---|---|
| Marmot's identity | `tenant_id` and `client_id`. Add a federated credential to the app registration that trusts Marmot's issuer; the Connect step shows it with your pipeline's values filled in. No secret is stored |
| Client secret | `tenant_id`, `client_id` and `client_secret` |
| Connect to Power BI | On a Marmot with a Power BI connection, select **Connect to Power BI** and sign in as a Fabric administrator. Marmot sets `access_token` before each run. The admin scopes need an administrator's consent in Entra ID |

`access_token` also takes an Entra access token for the Power BI service directly.

## Tools

On a runner that allows tools, the plugin offers typed tools for semantic model refreshes. Writes reach only the workspaces listed in `tools.workspaces`, and each one runs only against the state its plan saw.

| Tool | What it does | Risk |
|---|---|---|
| `get_refresh_history` | Reads a semantic model's recent refreshes | Read |
| `get_refresh_schedule` | Reads its refresh schedule | Read |
| `refresh_dataset` | Starts a full refresh, refused while one is running | Costly, cannot be undone |
| `cancel_refresh` | Cancels a running refresh | Costly, cannot be undone |
| `disable_scheduled_refresh` | Turns scheduled refresh off | Bounded, undone by turning it on |
| `enable_scheduled_refresh` | Turns it back on with its days and times | Bounded, undone by turning it off |

The app registration needs to be a member or admin of the workspace for these. Every call carries the task run in its user agent, which Power BI's activity log records. No tool changes a model's definition, data sources, credentials or owner.

The `refresh_failed` trigger polls the refreshable semantic models in the workspaces a runner's policy names and reports each refresh that fails after the watch starts.
