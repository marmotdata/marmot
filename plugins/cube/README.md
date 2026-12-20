The Cube plugin catalogues a Cube semantic layer, Cube Core or Cube Cloud, through its REST API: cubes and views, with their measures and dimensions as columns and their segments, hierarchies, joins and pre-aggregations in metadata. Lineage runs from the warehouse tables cubes read, between joined cubes and from cubes to the views built on them. Everything comes from Cube's meta endpoint, so the plugin sees the cubes and views the token's security context can see.

Discovery reads the data model only. Preview and the query tool run queries through Cube, so they return rows from the warehouse, marked untrusted.

## Before you start

Cube accepts tokens signed with its API secret, `CUBEJS_API_SECRET`; give the plugin the secret and it signs a ten-minute token for each run, tool call and preview, or sign a token yourself. The token needs the `meta` and `data` API scopes, and `jobs` for pre-aggregation builds. Cube Core grants `meta` and `data` by default; add `jobs` with `CUBEJS_DEFAULT_API_SCOPES` or `contextToApiScopes`.

## Naming

Cubes and views are named by their name in the data model, for example `mrn://asset/cube/cube/orders`.

To find the table a cube reads, the plugin asks Cube for the SQL of a one-member query on the cube and reads the table named for the cube in it; Cube compiles that SQL without running anything in the warehouse. Cube does not say what its data source is, so set the warehouse type, and the database and host where the table names need them, to the values Cube itself runs with. Tables are then named as the Snowflake, BigQuery, Unity Catalog, PostgreSQL, Redshift, SQL Server, MySQL or ClickHouse plugin names them. Levels a name leaves out come from the database setting, with `public` or `dbo` as the default schema. Without a warehouse zone, tables on servers reached by host carry the host and port for Marmot to resolve.

## Limits

A cube defined by `sql_table` or a plain `SELECT * FROM table` maps to its table; a cube whose SQL filters, joins or computes gets no table. Only cubes on Cube's default data source are mapped. Cube may refuse to give the SQL of a cube that is not public, and the cube is then catalogued without a table; any other read that fails fails the whole run, so a denied read never reads as a removal.
