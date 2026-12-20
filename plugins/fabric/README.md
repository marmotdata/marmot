The Microsoft Fabric plugin catalogues the data engineering items of a Fabric tenant through the Fabric REST API: workspaces, lakehouses with their tables and shortcuts, warehouses, SQL analytics endpoints, notebooks, data pipelines, Spark job definitions, eventhouses, KQL databases, eventstreams, mirrored databases and environments. Workspaces contain their items, lakehouses and mirrored databases their tables, and eventhouses their KQL databases. A lakehouse or mirrored database feeds its SQL analytics endpoint, the storage a shortcut points at feeds the lakehouse or table, and a mirrored table is fed by the source table it copies. With item definitions read, each data pipeline links to the notebooks, Spark job definitions, pipelines, dataflows and semantic models its activities run, inside ForEach, If, Switch and Until too.

Semantic models, reports, dashboards and dataflows are left to the Power BI plugin. The plugin runs no queries: a warehouse or SQL analytics endpoint is queried over SQL Server's TDS protocol, which the Fabric REST API does not offer.

## Before you start

Create an app registration in Microsoft Entra ID. In the Fabric admin portal under **Developer settings**, allow service principals to use Fabric APIs, for the whole organisation or a security group holding the app registration. Give it the Viewer role on each workspace to catalog, or Contributor to read item definitions and run tools: Fabric serves definitions only to Contributor or above. Mirror lineage reads the Fabric connection a mirror uses, so the app registration needs access to that connection too.

To sign in with Marmot's identity, with no secret stored, add a federated credential that trusts Marmot's issuer to the app registration; the form shows it with your pipeline's values filled in.

## Naming

The provider part is `power-bi`, because that is where the Power BI plugin already names this tenant's workspaces and items, so a tenant catalogued by both shows each workspace and item once when both pipelines have the same `zone`. Items are named by ID, which survives a rename, for example `mrn://asset/lakehouse/power-bi/<item-id>`.

A table is named `<item-id>.<schema>.<table>`, its OneLake path, with `dbo` for a lakehouse without schemas, which is also how its SQL analytics endpoint shows it. A shortcut to `Tables/orders` in another lakehouse so names the same asset as that lakehouse's `orders` table. A shortcut directly under `Tables` with a listed table's name feeds that table; any other shortcut feeds its lakehouse.

Shortcut targets in ADLS Gen2 or Blob Storage are named as the Azure Blob plugin's containers, with the account's blob host as a hint, and S3 and GCS targets as those plugins' buckets. Mirrors of Snowflake, Azure SQL Database, Azure SQL Managed Instance, SQL Server and Azure Database for PostgreSQL link to those plugins' tables, with the server as a host hint where there is one. Pipeline edges to dataflows and semantic models name the Power BI plugin's assets.

## Limits

Fabric's tables listing refuses a schema-enabled lakehouse, so such a lakehouse is catalogued without tables, and warehouse tables need a SQL connection, so warehouses have none either. Tables carry no columns, because the REST API does not return them. S3-compatible, Dataverse, OneDrive and external data share shortcuts get no edge, nor do other mirror sources, pipeline activities that pick their item with an expression, or Copy activities. A request Fabric refuses or a listing that fails fails the run, so a partial read never removes what the catalog holds.
