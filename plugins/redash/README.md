The Redash plugin catalogues the dashboards, visualization widgets, saved queries and data sources of a Redash instance. A widget becomes a chart named `<dashboard name>/<visualization name>`, and a saved query a data model object. Each dashboard contains its charts, each query feeds the charts built on it, and each data source feeds its queries.

The tables a query's SQL reads feed that query, named the way the plugin owning the queried system names them, for example `mrn://asset/table/postgresql/shop.public.orders` for PostgreSQL and `<project>.<dataset>.<table>` for BigQuery. The data source's host and port go along so Marmot picks the zone that owns that server. A data source type Marmot has no naming rule for produces no table edge.

## Before you start

Copy a user API key from the Redash user profile page. The plugin sees what that user can see.

## Limits

Redash allows two dashboards or two queries to share a name; a repeat gets its Redash ID appended, for example `Revenue (2)`. Set `zone` when you catalogue more than one Redash.
