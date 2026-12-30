The StarRocks plugin catalogues the databases, tables, views and asynchronous materialized views of a StarRocks cluster. It connects to a frontend (FE) node on the MySQL query port and records what a StarRocks table has and a plain SQL table does not: the key model, the aggregate function of each value column, partitioning, bucketing and the sort key.

Each configuration block discovers one catalog, `default_catalog` (the cluster's own storage) unless `catalog` names an external one. Add a second run to cover a second catalog.

Each table's metadata lists its foreign keys under `foreign_keys`: the columns of each key, and the table and columns it references, with the database when it is another one and the catalog too when that is another. A table with more than 50 keys lists the first 50 and gives the total as `foreign_key_count`. They come from the `foreign_key_constraints` table property.

## Required permissions

The user needs read access to the databases you want in the catalog:

```sql
CREATE USER 'marmot_reader'@'%' IDENTIFIED BY 'your-password';
GRANT SELECT ON shop.* TO 'marmot_reader'@'%';
```

`SHOW CATALOGS`, `SHOW DATABASES` and `SHOW CREATE TABLE` only return objects the user can read, so a user with no grants discovers nothing rather than failing.

## Limits

Row counts and sizes come from `information_schema.tables`, which StarRocks fills in from backend tablet reports. A cluster that has not reported yet, the `starrocks/allin1-ubuntu` image in particular, returns 0 for both. Set `include_statistics: false` to leave them out.
