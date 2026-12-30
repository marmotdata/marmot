The Oracle plugin catalogues the schemas of an Oracle database with their tables, views, materialized views and stored procedures. Lineage comes from foreign keys, including references into another discovered schema, and from the base tables each view's SQL reads. No Oracle Instant Client is needed on the host. Sequences are not discovered.

Oracle users treat a schema as the database, so each schema becomes a `Database` asset named after the schema (`HR`). Objects are named after themselves (`EMPLOYEES`), and their MRN is rooted in the service name or SID and the schema, for example `mrn://asset/table/oracle/freepdb1.hr.employees`. Names keep the case Oracle stores them in, while the MRN is lowercase. Set `zone` to a short name such as `prod-eu` when you run two servers of the same kind, and it becomes part of every MRN. The name is one you choose, not a cloud availability zone.

With `discover_foreign_keys` on, the default, each table's metadata lists its foreign keys under `foreign_keys`: the columns of each key, and the table and columns it references. A table with more than 50 keys lists the first 50 by name and gives the total as `foreign_key_count`.

## Required permissions

The user needs to read the data dictionary and the objects it should catalogue:

```sql
CREATE USER marmot_reader IDENTIFIED BY "your-password";
GRANT CREATE SESSION TO marmot_reader;
GRANT SELECT ANY TABLE TO marmot_reader;
```

`ALL_*` dictionary views only list objects the user can access. Procedures, functions and packages need `EXECUTE ANY PROCEDURE` (or an `EXECUTE` grant per object) to show up. Row counts and sizes come from optimizer statistics, so run `DBMS_STATS.GATHER_SCHEMA_STATS` for schemas that have never been analysed. Sample data previews read the table directly, so they need `SELECT` on it.

With `use_dba_views: true` the plugin reads `DBA_*` views instead, which list every object regardless of grants. That needs `SELECT ANY DICTIONARY` (or `SELECT_CATALOG_ROLE`):

```sql
GRANT SELECT ANY DICTIONARY TO marmot_reader;
```

## Querying

Marmot can run read-only SQL against this source. Only a single `SELECT` or `WITH` statement is accepted: PL/SQL blocks, `CALL`, `EXEC`, `ALTER SESSION`, `LOCK TABLE`, `FOR UPDATE`, DML, DDL and inline `WITH` functions are refused before they reach Oracle. What gets through runs in a `SET TRANSACTION READ ONLY` transaction that is always rolled back.

Oracle cannot say which tables a statement reads without running or writing something, so a query needs a grant on the whole source rather than on single tables. That makes the connecting user the boundary that matters: for querying, use a dedicated user with `SELECT` only on what callers may read, not `SELECT ANY TABLE`. A function marked `PRAGMA AUTONOMOUS_TRANSACTION` can write and commit even from a `SELECT`, so the user must not hold `EXECUTE` on any function or package that writes.
