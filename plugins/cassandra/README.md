The Cassandra plugin reads keyspaces, tables and materialized views from the `system_schema` tables over CQL, so it works with Cassandra 3.0 and later.

Tables and views are identified in their MRN by `keyspace.table`, the same identity the OpenMetadata plugin projects for a Cassandra service, so the two routes land on one asset. Set `zone` to a short name such as `prod-eu` when you run two clusters of the same kind, and it becomes part of every MRN. The name is one you choose, not a cloud availability zone.

## Required permissions

The user needs to read the schema tables, plus the keyspaces it should preview sample data from:

```sql
CREATE ROLE marmot_reader WITH PASSWORD = 'your-password' AND LOGIN = true;
GRANT SELECT ON KEYSPACE system_schema TO marmot_reader;
GRANT SELECT ON KEYSPACE your_keyspace TO marmot_reader;
```

## Limits

- Column and index counts are reported per table, but not row counts: Cassandra keeps no row estimate and `COUNT(*)` is a full cluster scan.
- DataStax Astra secure connect bundles are not supported. Connect with hosts and TLS instead.
