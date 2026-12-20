The Dremio plugin catalogues a Dremio cluster or a Dremio Cloud project: sources, spaces, folders, tables and views, with their columns. Wikis become descriptions, Dremio tags become tags, and each dataset's reflections are listed in its metadata. Views link to the datasets they read, and tables link to the assets of the systems behind their sources. The plugin also answers read-only data queries, previews tables and views, offers tools for reflections, metadata and jobs, and can watch for failing reflections and jobs.

Everything goes through Dremio's REST API, so the plugin needs nothing but HTTP or HTTPS to Dremio.

Assets are identified in their MRN by their full Dremio path, levels joined by dots, for example `mrn://asset/view/dremio/analytics.marts.revenue` or `mrn://asset/table/dremio/shop_pg.sales.orders`. Sources and spaces take their name alone. Set `zone` to a short name such as `prod-eu` when you catalogue more than one Dremio, and it becomes part of every MRN.

## What is read

| Assets | Type | Metadata |
|---|---|---|
| Sources | `Source` | name, source type, connection settings such as host, port and database (never credentials) |
| Spaces | `Space` | name |
| Folders, and the schemas or directories inside a source | `Folder` | path and the source or space it is in |
| Physical datasets | `Table` | path, quoted SQL name, format, owner, reflections, acceleration refresh policy |
| Virtual datasets | `View` | the same, with the view's SQL as its query and its SQL context |

Home spaces are left out unless `include_home_spaces` is on. `sources` and `spaces` narrow the catalogue to the names they list, and `include_sources` and `include_spaces` switch either side off. Wikis, tags, reflections and lineage each have an `include_` setting.

If a listing or a dataset's read fails, the run fails, so a missing privilege never withdraws the assets it would have read. When a metadata refresh time or an expiry flag changes between runs it is not recorded, so a second run over an unchanged Dremio changes nothing.

## Lineage

- Each source, space and folder CONTAINS what is directly inside it.
- A view DEPENDS_ON each dataset it reads, when that dataset is catalogued.
- A table in a source is FED by the matching asset of the system behind the source, so lineage continues into the plugin that catalogues that system.

| Source type | Linked asset |
|---|---|
| PostgreSQL | `table/postgresql/<database>.<schema>.<table>` |
| MySQL | `table/mysql/<database>.<table>` |
| SQL Server | `table/sql-server/<database>.<schema>.<table>` |
| Oracle | `table/oracle/<instance>.<schema>.<table>` |
| Amazon Redshift | `table/redshift/<database>.<schema>.<table>` |
| Snowflake | `table/snowflake/<database>.<schema>.<table>` |
| Hive | `table/hive/<database>.<table>` |
| AWS Glue | `table/glue/<database>.<table>` |
| Nessie, Iceberg REST and Snowflake Open Catalog | `table/iceberg/<namespace>.<table>` |
| Unity Catalog | `table/unity-catalog/<catalog>.<schema>.<table>` |
| Amazon S3, Google Cloud Storage | the bucket |
| Azure Storage | the container |
| Elasticsearch | the index |
| MongoDB | `collection/mongodb/<database>.<collection>` |

Where the source's settings name a host, the link carries it as a hint, and Marmot puts the link in the zone bound to that host once the other system's own pipeline has run. Where the hosts differ, for example because Dremio reaches the database through a proxy, name the zone in `source_zones`:

```yaml
source_zones:
  shop_pg: prod-eu
```

Other source types get no link.

## Required permissions

Marmot catalogues what the user it signs in as can see. Where Dremio has access control, on Dremio Software Enterprise and Dremio Cloud, give that user:

- `SELECT` on the sources and spaces you want catalogued, which is needed to read views' columns and parents, to preview data and to run queries
- the privilege to view job history, so the plugin can see which datasets a query read and report the jobs the tools and watcher ask about
- `ALTER REFLECTION` and `ALTER` on the datasets tools may change, and the privilege to cancel other users' jobs if `cancel_job` is allowed

Dremio OSS has no access control: any user sees everything.

## Signing in

| Method | Settings |
|---|---|
| Personal access token | `token`. Dremio Cloud and Dremio Software Enterprise issue tokens under **Account Settings → Personal Access Tokens**. |
| Username and password | `username` and `password`, on Dremio Software only. Marmot signs in for a session token and signs in again when it expires. |

For Dremio Cloud, set `url` to `https://api.dremio.cloud`, or `https://api.eu.dremio.cloud` for the EU control plane, and `project_id` to the project's ID. For Dremio Software, set `url` to the cluster's address, such as `https://dremio.example.com:9047`, and leave `project_id` empty.

Dremio has no connect button in Marmot: Dremio Cloud registers OAuth applications per organisation and publishes no fixed authorisation address for Marmot to send you to, and Dremio Software has no OAuth provider of its own.

## Data queries

A query must be a single `SELECT` or `WITH` statement. Statements that change anything, and `EXTERNAL_QUERY`, which passes SQL straight to a source, are refused before they reach Dremio. Dremio has no read-only session, so give the user only read privileges: that is the real boundary. Marmot learns which tables and views a query reads from Dremio's job history. When a query reads system tables, which are not catalogued, Marmot marks what it learned as incomplete. Each query starts with a comment naming the Marmot user who ran it, so Dremio's job list shows who asked. `query_timeout_seconds` (300 by default) bounds each query, after which Marmot cancels the job.

## Tools

Tools run on a runner whose policy names each one. Every parameter is a plain Dremio path or ID, or a bounded number, and every request is fixed, so a tool cannot run anything else. A change is planned first and runs only if the object is still as planned. Statements a change runs start with a comment naming the task run and identity that asked for it.

Changes act only on datasets under the paths `tools.datasets` lists. With none listed, no tool can change anything:

```yaml
tools:
  datasets:
    - analytics
    - shop_pg.sales.orders
```

- `refresh_reflections`: refresh every reflection that depends on a table now.
- `disable_reflection`, `enable_reflection`: stop a reflection being used and refreshed, or start it again. Each undoes the other.
- `refresh_metadata`: read a table's schema and files from its source again.
- `cancel_job`: cancel a running job. Every dataset the job reads must be one tools may change. A cancelled job cannot be resumed.

Reads, which need no approval but must still be named in the policy:

- `job_status`: a job's state, times, row count and any error. Error text is marked untrusted.
- `recent_jobs`: recent jobs that read a dataset, with their state, user, type and any error, without query text.
- `reflection_status`: a dataset's reflections, whether each can accelerate queries, when each last refreshed and its last failure.

## Watching for failures

The `dataset_failing` trigger polls Dremio every few minutes, every five by default, and fires when a reflection on a watched dataset fails to refresh, once for each new failure, and once for each failed job that read a watched dataset. List the datasets to watch by path; a source, space or folder covers everything in it.
