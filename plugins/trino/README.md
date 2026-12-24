The Trino plugin catalogues the catalogs of a Trino cluster, with their schemas, tables and views.

The plugin connects over HTTPS unless the config sets `secure: false`; plain HTTP is that explicit opt-out. Without a `port` it connects to 8443 while `secure` is on and to 8080 when it is off; an explicit `port` is always used as given. A `password` is sent over HTTPS only, since Trino refuses one over plain HTTP; an `access_token` signs in instead of a password.

Trino sits in front of other systems, and a catalog name says nothing about which server is behind it, so the plugin never guesses. Tables of a catalog not listed in `catalog_map` are Trino's own assets, named `<catalog>.<schema>.<table>`, for example `mrn://asset/table/trino/warehouse_pg.public.orders`, and the run log names each such catalog because its tables won't merge with the native plugin's.

To make a catalog's tables the same assets the native plugin discovers, map it in `catalog_map` to that plugin's zone and, for connectors whose native names start with a database, to the database:

```yaml
catalog_map:
  warehouse_pg:
    zone: prod-eu      # the zone option of the PostgreSQL plugin
    database: shop     # the database the catalog points at
  lake:
    zone: ""           # Hive or Iceberg catalogs need no database
```

A mapped table gets the native plugin's MRN, for example `mrn://asset/table/postgresql@prod-eu/shop.public.orders`. `database` is required for PostgreSQL, SQL Server, Oracle, Redshift and Snowflake (the database) and BigQuery (the project); without it such a catalog is treated as unmapped. Query grants resolve tables the same way. Set `zone` on the plugin itself to tell two Trino clusters apart.

## Required permissions

The connecting user needs `SELECT` access to `system.metadata.catalogs`, `system.metadata.table_comments` and each catalog's `information_schema`. If people query this source, give Marmot a user that can only read, and only what they may see, because its privileges are the real boundary on what a query can do.

## AI enrichment

When the cluster has [AI functions](https://trino.io/docs/current/functions/ai.html) configured, set `ai_catalog` to the AI connector's catalog. `ai_generate_descriptions` then writes a one-sentence description with `ai_gen` for tables that have no comment, and `ai_classify_tables` stores an `ai_classify` label from `ai_classify_labels` in each table's `ai_classification` metadata. Enrichment is best effort: after the first failure the plugin logs a warning, stops enriching and discovery carries on.
