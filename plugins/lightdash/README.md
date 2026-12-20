The Lightdash plugin catalogues a Lightdash organization through its REST API: projects with their warehouse and dbt settings, spaces, explores with their dimensions and metrics, saved charts and dashboards. Lineage runs from the dbt models and warehouse tables each explore is built on, through explores and charts, to dashboards. It works with Lightdash Cloud and self-hosted Lightdash.

| Asset | MRN | Lineage |
|---|---|---|
| Organization | `mrn://asset/organization/lightdash/<organization-uuid>` | `CONTAINS` its projects |
| Project | `mrn://asset/project/lightdash/<project-uuid>` | `CONTAINS` its explores and top-level spaces |
| Explore | `mrn://asset/explore/lightdash/<project-uuid>.<explore>` | `FEEDS` each chart that queries it; its dbt models and warehouse tables `FEED` it |
| Space | `mrn://asset/space/lightdash/<space-uuid>` | `CONTAINS` its spaces, charts and dashboards |
| Chart | `mrn://asset/chart/lightdash/<chart-uuid>` | `FEEDS` each dashboard that shows it |
| Dashboard | `mrn://asset/dashboard/lightdash/<dashboard-uuid>` | |

Spaces, charts and dashboards are named by their Lightdash UUIDs, so renaming one keeps everything people added to it. An explore's dimensions and metrics, from its base table and every joined table, become its columns, named by the field IDs charts and query results use, such as `orders_status`, with each field's type, label, description and table. Time-interval dimensions such as `orders_ordered_at_day` are left out in favour of the dimension they come from. An explore that fails to compile is recorded with its errors and without columns. A chart saved inside a dashboard is catalogued from the dashboard's tile and belongs to that dashboard rather than to a space. Charts built in the SQL runner are not catalogued.

Metadata holds what stays put between runs. View counts change all day, so they are left out. Dashboards record their owner's email address, and charts and dashboards the name of whoever last changed them. Preview projects, which Lightdash creates for development branches, are skipped unless `include_preview_projects` is set.

## dbt and warehouse lineage

Each table of an explore, the base table and every join, links to two upstream assets.

The dbt model it was built from gets the MRN the dbt plugin gives it: `mrn://asset/model/dbt/<database>.<schema>.<relation>`, where the relation is the table dbt built, so an alias counts. Set `dbt_zone` to the `zone` of the dbt plugin that catalogs the same dbt project.

The warehouse table it reads gets the MRN the warehouse's own Marmot plugin gives it, from the project's warehouse connection:

| Lightdash warehouse | Table MRN |
|---|---|
| Snowflake | `mrn://asset/table/snowflake/<database>.<schema>.<table>` |
| BigQuery | `mrn://asset/table/bigquery/<project>.<dataset>.<table>` |
| Databricks | `mrn://asset/table/unity-catalog/<catalog>.<schema>.<table>` |
| PostgreSQL | `mrn://asset/table/postgresql/<database>.<schema>.<table>` |
| Redshift | `mrn://asset/table/redshift/<database>.<schema>.<table>` |
| Trino | `mrn://asset/table/trino/<catalog>.<schema>.<table>` |
| ClickHouse | `mrn://asset/table/clickhouse/<database>.<table>` |
| Athena | `mrn://asset/table/glue/<database>.<table>`, with the data catalog first when it is not `AwsDataCatalog` |
| DuckDB | `mrn://asset/table/duckdb/<database>.<schema>.<table>` |

Set `warehouse_zone` to the `zone` of the warehouse's plugin. Without it, PostgreSQL and Redshift tables carry the connection's host and port as a hint for Marmot to resolve. Tables are always named as tables: Lightdash does not say how a model is materialized, so a model built as a view links to a table of the same name. Explores built on SQL rather than a dbt model get no upstream lineage. To catalog projects on different warehouses in different zones, run one pipeline per project with `projects`.

## Signing in

Create a personal access token under **Settings > Personal access tokens** and set it as `api_token`, or use a service account token and set `token_type` to `service_account`. Lightdash offers no OAuth sign-in for its API, so the plugin has no Connect to Lightdash button.

The token's user needs view access to the projects, spaces and content to catalog: the Viewer project role covers discovery. Warehouse and dbt credentials are never read; Lightdash leaves them out of its answers and the plugin reads only the names of places. Tools need more: Interactive Viewer to run charts, Editor to move content and send scheduled deliveries, Developer to refresh a dbt project and read validation results.

## Configuration

```yaml
base_url: "https://app.lightdash.cloud"
api_token: "${LIGHTDASH_API_TOKEN}"
projects:
  - "Analytics"
dbt_zone: "prod-dbt"
warehouse_zone: "prod-snowflake"
tags:
  - "lightdash"
```

| Setting | Default | What it does |
|---|---|---|
| `base_url` | | Your instance, https, or http on `localhost` only |
| `api_token` | | The personal access token or service account token |
| `token_type` | `personal_access_token` | `personal_access_token` or `service_account` |
| `projects` | | Only these projects, by name or UUID |
| `include_preview_projects` | `false` | Also catalog preview projects |
| `include_spaces` | `true` | Catalog spaces |
| `include_charts` | `true` | Catalog saved charts, one request per chart |
| `include_dashboards` | `true` | Catalog dashboards, one request per dashboard |
| `include_fields` | `true` | Record dimensions and metrics as columns |
| `discover_lineage` | `true` | Send the lineage edges in the asset table and from dbt models and warehouse tables |
| `dbt_zone` | | Zone of the dbt plugin's assets |
| `warehouse_zone` | | Zone of the warehouse plugin's assets |
| `tools.allowed_writes` | | Write tools that may run, by name; empty allows none |

## Removal and failures

A project, space, explore, chart or dashboard that Lightdash stops returning is withdrawn on the next run, as the MRNs page of the Marmot docs describes. Any read that fails fails the whole run, such as an explore the token may not read or a chart's details. A denied read therefore never wipes metadata or reads as a removal. A dashboard tile pointing at a chart Lightdash no longer has is skipped.

Reads are retried on rate limits and server errors, up to a minute per wait.

## Tools

Tools run only in a runner that allows them, and write tools only when `tools.allowed_writes` names them.

| Tool | Changes | Risk | Undone by |
|---|---|---|---|
| `run_chart` | Nothing: runs a saved chart's query and returns up to `limit` rows, at most 500 | Read | |
| `get_validation_results` | Nothing: the project's latest content validation results | Read | |
| `send_scheduled_delivery` | Sends an enabled scheduled delivery to its destinations now | Costly, irreversible | |
| `move_chart` | Moves a chart to another space in its project | Bounded | `move_chart` back |
| `move_dashboard` | Moves a dashboard to another space in its project | Bounded | `move_dashboard` back |
| `refresh_dbt_project` | Pulls the project's dbt project from Git or dbt Cloud and compiles it again | Costly, irreversible | |

Each change is planned first. Execution reads the target again and refuses when it changed since the plan, such as a delivery someone edited in between. A plan to send a delivery lists its email recipients and Slack channels; Microsoft Teams and Google Chat destinations show only their type because their webhook URLs are secrets. Charts saved inside a dashboard cannot be moved on their own. Projects deployed with the Lightdash CLI have nothing to pull, so `refresh_dbt_project` refuses them; deploy those with the CLI. Rows, names and validation messages come back marked untrusted. Lightdash records each change against the token's user, so the plugin logs the task run and the person behind it.

## Triggers

| Trigger | Fires |
|---|---|
| `delivery_failed` | Once for each failed or partly failed run of a scheduled delivery that happens while the trigger runs, read from the latest 100 runs of each project |
| `validation_error` | Once for each content validation error; an error that clears and comes back fires again |

Both poll every 10 minutes unless `interval_minutes` says otherwise. Each event names the delivery, chart, dashboard or project it is about, and carries names and error messages only as untrusted detail.
