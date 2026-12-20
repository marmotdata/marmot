The Cube plugin catalogues a Cube semantic layer, Cube Core or Cube Cloud, through its REST API: cubes and views, with their measures, dimensions, segments, hierarchies, joins and pre-aggregations. Lineage runs from the warehouse tables cubes read, between joined cubes and from cubes to the views built on them.

| Asset | MRN | Lineage |
|---|---|---|
| Cube | `mrn://asset/cube/cube/<cube>` | the warehouse table it reads `FEEDS` it; each cube it joins `DEPENDS_ON` into it; it `FEEDS` each view that takes members from it |
| View | `mrn://asset/view/cube/<view>` | |

Everything comes from Cube's meta endpoint with extended meta, so it lists the cubes and views the token's security context can see. A cube's or view's dimensions and measures become its columns, with each member's type, description, title, aggregation and whether it is a primary key or hidden. Metadata holds the cube's title, whether it is public, the model file it is defined in, the table it reads and its data source. It also lists the cubes it joins, its segments, hierarchies and pre-aggregations, and the custom `meta` the data model sets on it. A view's metadata lists the cubes it takes members from.

## Warehouse lineage

To find the table a cube reads, the plugin asks Cube for the SQL of a one-member query on the cube. It reads the table named for the cube in that SQL. Cube compiles that SQL without running anything in the warehouse. A cube defined by `sql_table` maps, and so does one defined by a plain `SELECT * FROM table`; a cube whose SQL filters, joins or computes gets no table.

Cube does not say what its data source is, so set `db_type`, and `db_name` and `db_host` where the table names need them, to the values Cube itself runs with:

| `db_type` | Table MRN |
|---|---|
| `snowflake` | `mrn://asset/table/snowflake/<database>.<schema>.<table>` |
| `bigquery` | `mrn://asset/table/bigquery/<project>.<dataset>.<table>`, with the project in `db_name` |
| `databricks-jdbc` | `mrn://asset/table/unity-catalog/<catalog>.<schema>.<table>`, with the catalog in `db_name` |
| `postgres` | `mrn://asset/table/postgresql/<database>.<schema>.<table>` |
| `redshift` | `mrn://asset/table/redshift/<database>.<schema>.<table>` |
| `mssql` | `mrn://asset/table/sql-server/<database>.<schema>.<table>` |
| `mysql`, `clickhouse` | `mrn://asset/table/<provider>/<database>.<table>` |

Levels a name leaves out come from `db_name`, with `public` or `dbo` as the default schema. Set `warehouse_zone` to the zone of the warehouse's own pipeline so the edges land on the tables it catalogs. Without it, tables on servers reached by host carry `db_host` and `db_port` as a hint for Marmot to resolve. Only cubes on Cube's default data source are mapped.

## Signing in

Cube accepts tokens signed with its API secret, `CUBEJS_API_SECRET`. Set the secret as `api_secret` and the plugin signs a token that lasts ten minutes for each run, tool call and preview. When your deployment picks a tenant or data source from the security context, set its claims in `security_context`. To sign tokens yourself instead, leave `api_secret` empty and set `api_token`. Cube has no OAuth sign-in for its API, so the plugin has no Connect to Cube button.

The token needs the `meta` and `data` API scopes, and `jobs` for pre-aggregation builds. Cube Core grants `meta` and `data` by default; add `jobs` with `CUBEJS_DEFAULT_API_SCOPES` or `contextToApiScopes`.

## Configuration

```yaml
base_url: "https://example.cubecloud.dev"
api_secret: "${CUBEJS_API_SECRET}"
db_type: "snowflake"
db_name: "ANALYTICS"
tags:
  - "cube"
```

| Setting | Default | What it does |
|---|---|---|
| `base_url` | | Your deployment's address. The plugin adds `/cubejs-api/v1` unless the address already ends in `/v1` |
| `api_secret` | | Cube's API secret, to sign tokens with |
| `api_token` | | A token to use when `api_secret` is empty |
| `security_context` | | Claims for the tokens the plugin signs |
| `include_members` | `true` | Record measures and dimensions as columns |
| `discover_lineage` | `true` | Send the lineage edges in the asset table; finding tables costs one request per cube |
| `db_type`, `db_name`, `db_host`, `db_port` | | Cube's default data source, as in `CUBEJS_DB_TYPE`, `CUBEJS_DB_NAME`, `CUBEJS_DB_HOST` and `CUBEJS_DB_PORT` |
| `warehouse_zone` | | Marmot zone of the warehouse's own pipeline |
| `allow_pre_aggregation_builds` | `false` | Let tasks build pre-aggregations |

## Removal and failures

A cube or view that Cube stops returning is withdrawn on the next run, as the MRNs page of the Marmot docs describes. Any read that fails fails the whole run, so a denied read never wipes metadata or reads as a removal. The one exception is a cube that is not public: Cube may refuse to give its SQL, and the cube is then catalogued without a table.

## Preview

Previewing a cube or view runs a query of its first five dimensions and first three measures through Cube and shows up to ten rows. Public members are used when the cube has any.

## Tools

Tools run only in a runner that allows them.

| Tool | Changes | Risk |
|---|---|---|
| `run_semantic_query` | Nothing: runs a query of measures, dimensions, segments, one time dimension, one filter and one sort, and returns up to `limit` rows, at most 500 | Read |
| `get_generated_sql` | Nothing: returns the SQL Cube would run for such a query and the pre-aggregations it would use | Read |
| `build_pre_aggregation` | Builds one pre-aggregation now, for one time zone, and reports its build job | Bounded, self-healing |

Every member a query names is checked against the data model before Cube sees the query. A build is refused unless the pipeline sets `allow_pre_aggregation_builds`. It is planned first: the plan names the pre-aggregation's definition, and execution refuses when the definition changed since the plan. A build replaces the pre-aggregation's table with a fresh one from the same definition, as Cube's refresh schedule does, and it queries the warehouse. Each call carries the task run in its request ID, which Cube logs. Rows and SQL come back marked untrusted.
