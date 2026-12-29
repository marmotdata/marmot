The Power BI plugin catalogues a Power BI tenant through the read-only admin scanner API: workspaces, semantic models with their tables, columns and measures, reports, dashboards, dataflows and datamarts, and the Fabric items a scan returns, such as lakehouses and warehouses. Lineage runs from the warehouse tables a semantic model's Power Query reads, through the semantic model, to the reports and dashboards built on it.

Power BI queues each scan, in batches of 100 workspaces, and the plugin waits for it. A failed scan, a refused request or a semantic model whose schema Power BI could not read fails the run, so a partial read never removes what the catalog holds. The date tables Power BI adds by itself (`LocalDateTable_*` and `DateTableTemplate_*`) are left out.

## Before you start

The scanner API is an admin API. Create an app registration in Microsoft Entra ID with no Power BI API permissions and add it to a security group. In the Fabric admin portal under **Admin API settings**, allow that group in these settings:

- **Service principals can use read-only admin APIs**
- **Enhance admin APIs responses with detailed metadata**
- **Enhance admin APIs responses with DAX and mashup expressions**

Without the last two, scans return no tables or expressions. To sign in with Marmot's identity, add a federated credential to the app registration that trusts Marmot's issuer; the form shows it with your pipeline's values filled in. To connect with a Fabric administrator's account instead, an administrator must consent to the admin scopes in Entra ID.

For the refresh tools, the app registration must also be a member or admin of each workspace it acts on. Every tool call carries the task run, chat turn or MCP call in its user agent, which Power BI's activity log records.

## Naming

Items are named by their ID, which survives a rename, for example `mrn://asset/report/power-bi/<report-id>`, and a table by its semantic model ID and table name. Set `zone` when you catalogue more than one tenant.

A table's Power Query expression, directly or through a shared expression of its semantic model, is turned into the table the warehouse's own plugin catalogues. The navigator expressions for SQL Server, Azure SQL and Synapse (`Sql.Database`), PostgreSQL, MySQL, Snowflake, Databricks (linked to Unity Catalog) and BigQuery are read. A SQL Server, PostgreSQL or MySQL edge also names the server, so Marmot puts it in the zone of the pipeline that catalogues that server. A dataflow or datamart has no table expressions in a scan, so it is linked to the SQL Server, PostgreSQL or MySQL database its datasource names. Native queries and other connectors get no edge.
