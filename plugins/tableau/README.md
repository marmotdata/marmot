The Tableau plugin catalogues the workbooks, sheets, dashboards and data sources of a Tableau Cloud or Tableau Server site. It reads content through the Metadata API and projects, data sources and extract refresh tasks through the REST API. Data sources are linked to the database tables they read, down to the column where Tableau maps a field to one, and to the workbooks and sheets that use them; a workbook contains its sheets and dashboards, and a dashboard the sheets on it.

A data source's columns are its fields, with the role and the formula of a calculated field; group, bin, set and hierarchy fields are left out, because they are built from other fields. A workbook's embedded data source that only points at a published one is not catalogued, and its sheets are linked to the published data source. A run that cannot read everything fails and withdraws nothing, including when the Metadata API answers with partial results over its node limit.

## Before you start

The user needs to view the content to catalogue, and the Metadata API must be on, which it is on Tableau Cloud. On Tableau Server, an administrator turns it on with `tsm maintenance metadata-services enable`. Reading extract refresh tasks needs a site administrator or the content's owner.

A direct trust connected app's token asks for `tableau:content:read`, `tableau:tasks:read` and `tableau:jobs:read` for discovery. The tools also need `tableau:jobs:update`, `tableau:tasks:run`, `tableau:datasources:refresh`, `tableau:workbooks:refresh` and `tableau:tags:update`. Every tool request carries the task run, chat turn or MCP call in its `User-Agent`, which Tableau records in its logs.

## Naming

Content is named by its project path from the top-level project down, for example `mrn://asset/workbook/tableau/sales.reporting.sales-overview` for the workbook Sales Overview in the project Reporting under Sales; a sheet or embedded data source adds its own name after the workbook's. Content in a personal space is under `personal-space`. When two objects would get the same MRN, the second gets its Metadata API ID added. Set `zone` to a short name such as `prod-eu` when you catalogue more than one site.

A table is named the way its own Marmot plugin names it, so the edge lands on the asset that plugin catalogues. PostgreSQL, SQL Server and Azure SQL Database, Redshift, MySQL, MariaDB, Oracle (by service name), Snowflake and BigQuery connections are linked, Databricks to Unity Catalog and Athena to Glue. For a server reached by host name, the host and port go along, so Marmot picks the zone that server belongs to. Tables of other connection types, such as files and web data connectors, get no edge.
