---
name: add-migration
description: Use when changing the Marmot Postgres schema. Covers naming the migration file, the tern up and down format, keeping the previous release working, concurrent index builds, permission seeding and testing with pgtest.
---

# Add a migration

Migrations are SQL files in `internal/store/postgres/migrations/`, embedded in the binary and run by tern at
startup (`internal/store/postgres/setup.go`).

## 1. The file

1. Name it with the next number: `ls internal/store/postgres/migrations | tail -1`, add one, zero-padded to six
   digits: `000100_<what_it_does>.sql`. If another branch took the number, renumber yours before merging.
2. Layout:

   ```sql
   -- One comment line saying why the change exists.
   CREATE TABLE IF NOT EXISTS ...;

   ---- create above / drop below ----

   DROP TABLE IF EXISTS ...;
   ```

3. Use `IF NOT EXISTS` and `IF EXISTS` so a partly applied migration can rerun.
4. Never edit a migration that has been released; add a new one (R-DB-2).

## 2. Keep the previous release working (R-DB-1)

A database can be ahead of the binary during a rollback or rolling upgrade, and Marmot then starts without
migrating. So:

- Add tables, columns (nullable or with a default) and indexes freely.
- Do not drop, rename or change the type of anything the previous release reads. Stop using it in one release,
  drop it in a later one.
- A `NOT NULL` column on an existing table needs a default.
- `removed_rows` holds rows of the tables in `keptTables` (`internal/core/asset/put_away.go`) as JSON. A migration
  that renames or retypes a column of one also rewrites them there.
- A new table with a key to `assets` is named in `keptTables` or `letGo` there, or a test fails.

## 3. Indexes on existing tables (R-DB-3)

Build them concurrently, outside a transaction, as in `000099_runs_run_id_index.sql`:

```sql
---- tern: disable-tx ----
CREATE INDEX CONCURRENTLY IF NOT EXISTS idx_<table>_<cols> ON <table> (<cols>);

---- create above / drop below ----

DROP INDEX CONCURRENTLY IF EXISTS idx_<table>_<cols>;
```

Keep table changes out of a `disable-tx` file: without a transaction a failure leaves them half applied.

## 4. Permissions

A new permission is an `INSERT INTO permissions (name, description, resource_type, action)` plus grants in
`role_permissions`, as in `000056_plugin_serve.sql`.

## 5. Test

- Every `pgtest.TempDB(t)` database runs all migrations, so `make verify` with `MARMOT_TEST_POSTGRES_DSN` set
  applies yours (R-TEST-2).
- Add a store test in `internal/core/<concept>/` that uses the new schema.
- Check the down section by hand against a scratch database when it is not trivial.
