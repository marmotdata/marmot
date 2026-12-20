The Looker plugin catalogues a Looker instance through its API 4.0: folders, LookML projects, models, explores and views, database connections, Looks, dashboards and their tiles. Lineage runs from the warehouse tables views read, through views and explores, to Looks, tiles and dashboards.

| Asset | MRN | Lineage |
|---|---|---|
| Connection | `mrn://asset/connection/looker/<connection-name>` | |
| LookML project | `mrn://asset/lookml-project/looker/<project-id>` | `CONTAINS` its models and views |
| LookML model | `mrn://asset/lookml-model/looker/<model>` | `CONTAINS` its explores |
| Explore | `mrn://asset/explore/looker/<model>.<explore>` | `FEEDS` each Look and tile that queries it |
| LookML view | `mrn://asset/lookml-view/looker/<project-id>.<view>` | `FEEDS` each explore that uses it; the warehouse table it reads `FEEDS` it |
| Folder | `mrn://asset/folder/looker/<folder-id>` | `CONTAINS` its folders, Looks and dashboards |
| Look | `mrn://asset/look/looker/<look-id>` | `FEEDS` each tile that shows it |
| Dashboard | `mrn://asset/dashboard/looker/<dashboard-id>` | |
| Chart (a dashboard tile) | `mrn://asset/chart/looker/<dashboard-id>.<element-id>` | `FEEDS` its dashboard |

Folders, Looks and dashboards are named by their Looker IDs, so renaming one keeps everything people added to it. An explore's and a view's dimensions and measures become its columns, with each field's type, description and whether it is a measure. Owners are the email addresses of the users who own each Look and dashboard and created each folder.

Metadata holds what stays put between runs. View counts, favourites and the last time content was viewed change all day, so they are left out; the `get_content_usage` tool reads them instead.

## Warehouse lineage

Each view's `sql_table_name`, from its explore or join, is read through the Looker connection the explore uses and named the way the warehouse's own Marmot plugin names the table:

| Looker dialect | Table MRN |
|---|---|
| Snowflake | `mrn://asset/table/snowflake/<database>.<schema>.<table>` |
| BigQuery | `mrn://asset/table/bigquery/<project>.<dataset>.<table>` |
| Databricks | `mrn://asset/table/unity-catalog/<catalog>.<schema>.<table>`, for three-level names only |
| PostgreSQL | `mrn://asset/table/postgresql/<database>.<schema>.<table>` |
| Redshift | `mrn://asset/table/redshift/<database>.<schema>.<table>` |
| SQL Server | `mrn://asset/table/sql-server/<database>.<schema>.<table>` |
| MySQL, MariaDB, ClickHouse | `mrn://asset/table/<provider>/<database>.<table>` |

Levels a name leaves out come from the connection: its database and schema, `public` or `dbo` as the default schema, and for BigQuery the project Looker keeps in the connection's host. Set `connection_map` to put a connection's tables in a Marmot zone. Without it, tables on servers reached by host carry the host as a hint for Marmot to resolve. Derived tables, Liquid-templated names and other dialects get no warehouse lineage.

## Signing in

Create an API key for a Looker user under **Admin > Users > Edit keys**, and set its client ID and secret as `client_id` and `client_secret`. The plugin signs in with them and renews the access token when it expires. Looker's OAuth sign-in for the API needs an OAuth app registered on each instance by an administrator, so the plugin has no Connect to Looker button.

The user needs to see the LookML, connections, folders and content to catalogue: the Admin role, or a role with `see_lookml`, `see_lookml_dashboards`, `see_user_dashboards`, `see_looks`, `explore` and `see_users` on the models in scope. Connections need the Admin role or `see_datagroups`; turn off `include_connections` and `discover_lineage` without it. Tools need more: `see_schedules` and `create_schedules` to send a schedule, `save_content` with Manage Access on both folders to move content and `develop` to validate a project.

## Configuration

```yaml
base_url: "https://analytics.looker.com"
client_id: "${LOOKER_CLIENT_ID}"
client_secret: "${LOOKER_CLIENT_SECRET}"
folders:
  - "Finance"
connection_map:
  snowflake_prod: "prod"
tags:
  - "looker"
```

| Setting | Default | What it does |
|---|---|---|
| `base_url` | | Your instance, https only, with the API port if it has one, such as `https://analytics.looker.com:19999` |
| `client_id`, `client_secret` | | The API key |
| `folders` | | Only Looks and dashboards in these folders and the folders inside them, by name or ID |
| `models` | | Only these LookML models, with their explores and views |
| `include_looks` | `true` | Catalogue Looks, one request per Look |
| `include_dashboards` | `true` | Catalogue dashboards and their tiles, one request per dashboard |
| `include_fields` | `true` | Record dimensions and measures as columns |
| `include_connections` | `true` | Catalogue connections, without credentials |
| `include_owners` | `true` | Record owners, one request per user |
| `include_personal_folders` | `false` | Also catalogue users' personal folders and their content |
| `discover_lineage` | `true` | Send the lineage edges in the asset table and from warehouse tables |
| `connection_map` | | Marmot zone of each connection's warehouse, as connection name to zone |

Embed folders and LookML dashboards are never catalogued. A tile that merges several queries is catalogued without an upstream explore.

## Removal and failures

A folder, Look, dashboard, explore or view that Looker stops returning is withdrawn on the next run, as the MRNs page of the Marmot docs describes. Any read that fails fails the whole run, such as an explore the key may not read or a Look's details. A denied read therefore never wipes metadata or reads as a removal. A user Looker no longer has leaves the content without an owner.

Reads are retried on rate limits and server errors, up to a minute per wait.

## Tools

Tools run only in a runner that allows them.

| Tool | Changes | Risk | Undone by |
|---|---|---|---|
| `run_look` | Nothing: runs a saved Look and returns up to `limit` rows, at most 500 | Read | |
| `get_content_usage` | Nothing: a Look's or dashboard's views, favourites and last viewed time | Read | |
| `validate_lookml_project` | Nothing: runs the LookML validator on a project's production code | Read | |
| `send_schedule_now` | Sends an enabled schedule's content to its destinations now | Costly, irreversible | |
| `move_look` | Moves a Look between shared folders | Bounded | `move_look` back |
| `move_dashboard` | Moves a dashboard between shared folders | Bounded | `move_dashboard` back |

Each change is planned first. Execution reads the target again and refuses when it changed since the plan, such as a schedule someone edited in between. A plan to send a schedule lists its email recipients; other destinations, such as webhooks, show only their type because their addresses may hold secrets. Moves into or out of personal and embed folders are refused, because they change who can see the content in ways the shared folders' access settings do not show. Rows, titles and validator messages come back marked untrusted. Looker records each change against the API key's user, so the plugin logs the task run and the person behind it.

## Trigger

The `schedule_failing` trigger polls the instance's schedules and fires once per failed run of an enabled schedule, read from each schedule's last run status. A later failed run fires again and a successful run clears it. Each event names the schedule and its Look or dashboard, and carries the schedule's name only as untrusted detail.
