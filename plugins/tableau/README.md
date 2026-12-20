The Tableau plugin catalogues the workbooks, sheets, dashboards and data sources of a Tableau Cloud or Tableau Server site. It reads content through the Metadata API and projects, data sources and extract refresh tasks through the REST API. Data sources are linked to the database tables they read and to the workbooks and sheets that use them. Where Tableau maps a field to a table column, the link goes down to the column.

## Sign in

Sign in with a personal access token, or with a direct trust connected app:

| Method | Settings |
|---|---|
| Personal access token | `token_name`, `token_secret` |
| Connected app | `client_id`, `secret_id`, `secret_value` and `username`, the Tableau user the app signs in as |

Set `server_url` to the address you open Tableau at, such as `https://prod-uk-a.online.tableau.com`, and `site` to the site's content URL, the part after `/site/` in the browser. Leave `site` empty for the default site of Tableau Server.

Tableau allows one session per personal access token at a time. Give the pipeline its own token, because a sign-in with the same token elsewhere ends the pipeline's session.

A connected app's token asks for the scopes `tableau:content:read`, `tableau:tasks:read` and `tableau:jobs:read` for discovery. The tools also need `tableau:jobs:update`, `tableau:tasks:run`, `tableau:datasources:refresh`, `tableau:workbooks:refresh` and `tableau:tags:update`.

Tableau offers no OAuth sign-in for its REST and Metadata APIs, so the plugin has no "Connect to Tableau" button.

## Required permissions

The user needs to view the content to catalogue, and the Metadata API must be on, which it is on Tableau Cloud. On Tableau Server, an administrator turns it on with `tsm maintenance metadata-services enable`. Reading extract refresh tasks needs a site administrator or the content's owner.

## What it discovers

| Asset type | One per | MRN form |
|---|---|---|
| Workbook | workbook | `mrn://asset/workbook/tableau/<project path>.<workbook>` |
| Chart | worksheet | `mrn://asset/chart/tableau/<project path>.<workbook>.<sheet>` |
| Dashboard | dashboard | `mrn://asset/dashboard/tableau/<project path>.<workbook>.<dashboard>` |
| Data Source | published data source | `mrn://asset/data-source/tableau/<project path>.<data source>` |
| Data Source | data source embedded in a workbook | `mrn://asset/data-source/tableau/<project path>.<workbook>.<data source>` |

The project path runs from the top-level project down, for example `sales.reporting.sales-overview` for the workbook Sales Overview in the project Reporting under Sales. Content in a personal space is under `personal-space`. When two objects would get the same MRN, the second gets its Metadata API id added to its name.

A workbook that connects to a published data source holds an embedded data source that only points at it. That one is not catalogued, and the sheets that read it are linked to the published data source.

A data source's columns are its fields, with the role and the formula of a calculated field. Group, bin, set and hierarchy fields are left out, because they are built from other fields. A data source that uses custom SQL shows the SQL as its query.

Set `zone` to a short name such as `prod-eu` when you catalogue more than one Tableau site, and it becomes part of every MRN. The name is one you choose.

## Lineage

| Edge | From |
|---|---|
| Database table FEEDS data source | the tables Tableau reports upstream of a data source, including those named in its custom SQL, with column lineage from field to column |
| Published data source FEEDS published data source | a data source built on another |
| Data source FEEDS workbook | the published and embedded data sources a workbook uses |
| Data source FEEDS sheet | the data sources a sheet reads |
| Workbook CONTAINS sheet and dashboard | every worksheet and dashboard of a workbook |
| Dashboard CONTAINS sheet | the worksheets on a dashboard |

A table is named the way its own Marmot plugin names it, so the edge lands on the asset that plugin catalogues:

| Tableau connection | Table MRN |
|---|---|
| PostgreSQL | `mrn://asset/table/postgresql/<database>.<schema>.<table>` |
| SQL Server, Azure SQL Database | `mrn://asset/table/sql-server/<database>.<schema>.<table>` |
| Amazon Redshift | `mrn://asset/table/redshift/<database>.<schema>.<table>` |
| MySQL | `mrn://asset/table/mysql/<database>.<table>` |
| MariaDB | `mrn://asset/table/mariadb/<database>.<table>` |
| Oracle | `mrn://asset/table/oracle/<service>.<schema>.<table>` |
| Snowflake | `mrn://asset/table/snowflake/<database>.<schema>.<table>` |
| Google BigQuery | `mrn://asset/table/bigquery/<project>.<dataset>.<table>` |
| Databricks | `mrn://asset/table/unity-catalog/<catalog>.<schema>.<table>` |
| Amazon Athena | `mrn://asset/table/glue/<database>.<table>` |

For a server reached by host name, the host and port go along as a hint, so Marmot picks the zone that server belongs to. Tables of other connection types, such as files and web data connectors, get no edge.

## Metadata

Timestamps are the ones Tableau records for each object, never the time of the scan. Extract refresh schedules appear as the refresh type and frequency, such as `FullRefresh Daily`. The time of the next run and the count of failed runs change between runs, so they are left out; the `get_extract_refresh_tasks` tool returns them.

## Tools

Tools let Marmot tasks read and run extract refreshes. They run only in a runner that allows them, and the writes change only content in the projects listed in `tools.projects`, by name or id. With no projects listed, the writes are refused. Every request carries the task run in its `User-Agent`, which Tableau records in its logs.

| Tool | What it does | Risk |
|---|---|---|
| `list_extract_refresh_jobs` | Lists recent extract refresh jobs, optionally only failed ones | read |
| `get_job` | Returns one job, with the notes of a failed refresh | read |
| `get_extract_refresh_tasks` | Returns a workbook's or data source's refresh schedules, next run and failed run count | read |
| `refresh_extract` | Starts a full extract refresh of a workbook or published data source | costly, irreversible |
| `cancel_job` | Cancels an extract refresh job that has not finished | costly, irreversible |
| `add_workbook_tag` | Adds a tag to a workbook; undone by `remove_workbook_tag` | bounded |
| `remove_workbook_tag` | Removes a tag from a workbook; undone by `add_workbook_tag` | bounded |

Each write is planned first. Running it is refused if the workbook, data source or job changed after the plan, for example when the workbook was republished or its tags changed.

## Triggers

`extract_refresh_failed` polls the site's extract refresh jobs, every 300 seconds unless `poll_seconds` says otherwise, and fires once for each job that fails after the watch starts. The event names the job and carries the refreshed content's name.

## Removal

A workbook, sheet, dashboard or data source that the Metadata API stops listing is withdrawn on the next run. A run that cannot read everything fails and withdraws nothing, including when the Metadata API answers with partial results over its node limit. Lower `page_size` if a site hits that limit.
