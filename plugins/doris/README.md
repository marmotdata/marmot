The Doris plugin connects to a frontend over the MySQL protocol and catalogues databases, tables, views and async materialized views. It reads each table's model, partitioning, distribution and column aggregation types from its DDL, and records row counts, data sizes, foreign keys and lineage from the tables each view reads.

Each table's metadata lists its foreign keys under `foreign_keys`: the columns of each key, and the table and columns it references, with the database when it is another one. A table with more than 50 keys lists the first 50 by name and gives the total as `foreign_key_count`.

## Required permissions

The user needs to read the catalog and the definitions of views:

```sql
CREATE USER 'marmot_reader'@'%' IDENTIFIED BY 'your-password';
GRANT SELECT_PRIV, SHOW_VIEW_PRIV ON internal.*.* TO 'marmot_reader'@'%';
```

`SHOW_VIEW_PRIV` is what lets `SHOW CREATE VIEW` run; without it views are catalogued without their query or lineage.
