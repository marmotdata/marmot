The Fivetran plugin reads the Fivetran REST API and catalogues each destination, each connection as a Pipeline and the tables each connection writes. It links them into lineage from the source to the warehouse:

- Destination CONTAINS Pipeline, for each connection in the destination.
- Pipeline PRODUCES Table, for each table the connection syncs into the destination.
- Table FEEDS Pipeline, for each source table when the source is a database Marmot catalogues.
- Source table DEPENDS_ON destination table, with column lineage from each synced source column to the column it lands in, run by the connection.

Disabled schemas, tables and columns are left out, because Fivetran does not sync them.

## MRNs

| Asset | MRN |
|---|---|
| Destination | `mrn://asset/destination/fivetran/<destination-id>` |
| Connection | `mrn://asset/pipeline/fivetran/<connection-id>` |

Tables get the identity their own plugin gives them, so a table that this plugin and the warehouse's plugin both see is one asset. Fivetran federates: where both describe a table, the warehouse plugin's description, schema and metadata win.

| Destination service | Table MRN |
|---|---|
| `snowflake` | Snowflake `<database>.<schema>.<table>`, from the destination's database |
| `big_query`, `managed_big_query` | BigQuery `<project>.<dataset>.<table>` |
| `databricks` | Unity Catalog `<catalog>.<schema>.<table>` |
| `postgres_warehouse` and the RDS, Aurora, Google Cloud and Azure PostgreSQL destinations | PostgreSQL `<database>.<schema>.<table>` |
| `redshift` | Redshift `<database>.<schema>.<table>` |
| `sql_server_warehouse`, `sql_server_rds_warehouse`, `azure_sql_database`, `azure_sql_managed_db_warehouse` | SQL Server `<database>.<schema>.<table>` |
| `mysql_warehouse`, `mysql_rds_warehouse`, `aurora_warehouse` | MySQL `<schema>.<table>` |
| `maria_warehouse`, `maria_rds_warehouse` | MariaDB `<schema>.<table>` |
| `clickhouse` | ClickHouse `<schema>.<table>` |

Other destinations get their connections catalogued without tables or table lineage.

Source tables are named the same way for PostgreSQL, MySQL, MariaDB, SQL Server and Snowflake connections, from the database and host in the connection's config. A SaaS source such as Salesforce has no tables in Marmot, so its lineage starts at the connection.

## Zones

Tables in a warehouse reached by host, such as PostgreSQL or SQL Server, carry the host and port from Fivetran's config as a hint. Marmot picks the zone that owns that address. When that is not enough, name the zone in `destination_map` for every table of a destination, or in `connection_map` for one connection and provider. A `connection_map` entry wins over `destination_map`.

```yaml
destination_map:
  warehouse: snowflake-prod
connection_map:
  shop_pg:
    PostgreSQL: shop-eu
```

## Signing in

Create an API key in Fivetran under your user's or a service account's **API key** settings and set the key and its secret as `api_key` and `api_secret`. Discovery and the read tools need a role that can view the destinations and connections to catalogue. The write tools need a role that can manage those connections. Fivetran's API takes only an API key and secret, so the plugin has no sign-in with Marmot's identity or a connection.

## Columns

With `include_columns` on, the plugin reads the columns of each synced table that supports column settings, one request per table. Columns come with the name and type Fivetran gives them in the destination, the primary key and whether the column is hashed. Fivetran does not report whether a column is nullable. A column without a destination type shows as `unknown`. Turn `include_columns` off for accounts with many tables to save requests, at the cost of column schemas and column lineage.

A read that fails for one destination, connection, schema config or table fails the run, so a denied read never empties what the catalog holds. A connection whose schema has never been captured has no schema config, and is catalogued without tables.

## Tools

| Tool | Risk | What it does |
|---|---|---|
| `get_connection_status` | Read | Returns the connection's setup and sync state, its last success and failure, and its tasks and warnings |
| `list_sync_history` | Read | Returns the connection's most recent syncs and how each ended |
| `trigger_sync` | Bounded, self-healing | Starts a sync now; refused while the connection is paused or already syncing, and never restarts a running sync |
| `pause_connection` | Bounded, reversible | Pauses the connection; undone by `resume_connection` |
| `resume_connection` | Bounded, reversible | Resumes a paused connection; undone by `pause_connection` |
| `resync_table` | Costly, irreversible | Re-imports all of one table on the next sync; refused for tables in history mode, whose history a re-sync replaces |

Each write is planned first, and runs only while the connection still looks as it did in the plan. Fivetran has nowhere to record who made a change, so the task run and the person behind each write are written to the plugin's log.

## Triggers

`connection_failing` polls Fivetran, every five minutes by default, and fires once for each failed sync and once when a connection's setup breaks. A later failed sync fires again, and a successful sync clears it. The event names the connection and carries Fivetran's first task or warning message as untrusted detail.

## Limits

Fivetran rate-limits its API per account. A rate-limited request is retried after Fivetran's `Retry-After`, up to a minute; a longer wait fails the run.
