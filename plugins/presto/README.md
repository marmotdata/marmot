The Presto plugin catalogues the catalogs, schemas, tables and views of a Presto cluster.

Tables are Presto's own assets by default, named `<catalog>.<schema>.<table>`, for example `mrn://asset/table/presto/memory.shop.orders`. A catalog's connector says what kind of system it reads but not which server, so the plugin never guesses a native identity, and the run log names each catalog whose tables won't merge with a native plugin's.

To make a catalog's tables the same assets another Marmot plugin discovers (PostgreSQL, MySQL, Hive, Iceberg and the rest of the connector map), map it in `catalog_map` to that plugin's zone and, for connectors whose native names start with a database, to the database:

```yaml
catalog_map:
  warehouse_pg:
    zone: prod-eu      # the zone option of the PostgreSQL plugin
    database: shop     # the database the catalog points at
```

A mapped table gets the native plugin's MRN, for example `mrn://asset/table/postgresql@prod-eu/shop.public.orders`. `database` is required for PostgreSQL, SQL Server, Oracle, Redshift and Snowflake (the database) and BigQuery (the project). Memory and tpch tables always belong to Presto. Set `zone` on the plugin itself to tell two Presto clusters apart.

## Required permissions

The connecting user needs `SELECT` access to `system.metadata.catalogs`, `system.runtime.nodes` and each catalog's `information_schema`. `include_stats` also runs `SHOW STATS` per table. A password is only sent over HTTPS, so `secure: true` is required with one.
