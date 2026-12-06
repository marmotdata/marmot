The Redash plugin catalogues the dashboards, visualization widgets, saved queries and data sources of a Redash instance. A widget becomes a Chart named `<dashboard name>/<visualization name>`, and a saved query a Data Model Object. Each dashboard `CONTAINS` its charts, each query `FEEDS` the charts built on it, and each data source `FEEDS` its queries.

The tables a query's SQL reads become `FEEDS` edges into that query, named the way the plugin owning the queried system names them, for example `mrn://asset/table/postgresql/shop.public.orders` for PostgreSQL and `<project>.<dataset>.<table>` for BigQuery. The data source's host and port go along as a hint so Marmot picks the zone that owns that server. A data source type Marmot has no naming rule for produces no table edge. Table lineage rides on the queries, so it needs `include_queries`.

## Signing in

Copy a user API key from the Redash user profile page. The plugin sees what that user can see.

## Limits

Redash allows two dashboards or two queries to share a name; a repeat gets its Redash id appended, for example `Revenue (2)`. Archived dashboards are never returned by the Redash API, so `include_archived` only affects queries. Set `zone` when you catalogue more than one Redash; it becomes part of the MRN of every Redash asset.
