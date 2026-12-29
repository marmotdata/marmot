The Fivetran plugin reads the Fivetran REST API and catalogues each destination, each connection as a Pipeline and the tables each connection writes, with the columns Fivetran syncs. Each destination contains its connections, and each connection produces the tables it syncs. When the source is a database Marmot catalogues, its tables feed the connection, with column lineage from each synced source column to the column it lands in. Disabled schemas, tables and columns are left out, because Fivetran does not sync them.

## Before you start

Create an API key in Fivetran under your user's or a service account's **API key** settings. Discovery and the read tools need a role that can view the destinations and connections to catalogue, and the write tools a role that can manage those connections. Fivetran has nowhere to record who made a change, so the task run, chat turn or MCP call and the person behind each write are written to the plugin's log.

## Naming

Destinations and connections are named by ID, for example `mrn://asset/pipeline/fivetran/<connection-id>`.

Tables are named the way their warehouse's own plugin names them, so a table that this plugin and the warehouse's plugin both see is one asset, and where both describe it the warehouse plugin's description, schema and metadata win. This covers Snowflake, BigQuery, Databricks (as Unity Catalog), Redshift, ClickHouse, and the PostgreSQL, SQL Server, MySQL and MariaDB destinations, including their RDS, Aurora, Google Cloud and Azure forms. Other destinations get their connections catalogued without tables or table lineage.

Source tables are named the same way for PostgreSQL, MySQL, MariaDB, SQL Server and Snowflake connections, from the database and host in the connection's config. A SaaS source such as Salesforce has no tables in Marmot, so its lineage starts at the connection. Tables in a warehouse reached by host carry the host and port from Fivetran's config, so Marmot can pick the zone that owns that address; `destination_map` and `connection_map` name the zone outright.

## Limits

Fivetran does not report whether a column is nullable, and a column without a destination type shows as `unknown`. Columns cost one request per table, so turn them off for accounts with many tables, at the cost of column schemas and column lineage. A connection whose schema has never been captured is catalogued without tables. A read that fails for one destination, connection, schema config or table fails the run, so a denied read never empties what the catalog holds. Fivetran rate-limits its API per account, and a wait longer than a minute fails the run.
