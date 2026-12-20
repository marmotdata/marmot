The Snowflake plugin catalogues a Snowflake account: databases, schemas, tables, views and their columns, stages, Snowpipe pipes, streams, tasks, user-defined functions, stored procedures and warehouses. Dynamic, external, event and Iceberg tables are tables, and materialised views are views, with the kind in `object_type`. Object and column tags become metadata, and lineage comes from the account usage views. The plugin also answers read-only data queries, previews tables and offers tools for warehouses, tasks, dynamic tables and table grants.

Everything goes through the [SQL API](https://docs.snowflake.com/en/developer-guide/sql-api/index), one fixed statement at a time, so the plugin needs no driver and nothing but HTTPS to your account.

Assets are identified in their MRN by `database.schema.object`, for example `mrn://asset/table/snowflake/analytics.raw.orders`, using names exactly as Snowflake stores them, lowercased by the MRN. Databases and warehouses take their name alone. A function or procedure carries its argument signature, since Snowflake overloads them, for example `mrn://asset/function/snowflake/analytics.etl.to_cents(amount-number)`. Set `zone` to a short name such as `prod-eu` when you catalogue more than one account, and it becomes part of every MRN.

Row counts and sizes are recorded as the `asset.row_count` and `asset.size_bytes` statistics, not as metadata, because they move between runs.

## What is read

| Objects | Statement |
|---|---|
| Databases | `SHOW DATABASES` |
| Schemas, tables, views, columns, pipes, functions, procedures | `SELECT` on each database's `INFORMATION_SCHEMA` |
| Primary keys | `SHOW PRIMARY KEYS IN SCHEMA` |
| Stages, streams, tasks, dynamic table settings | `SHOW ... IN DATABASE`, which `INFORMATION_SCHEMA` does not cover |
| Warehouses | `SHOW WAREHOUSES` |
| Tags | `SNOWFLAKE.ACCOUNT_USAGE.TAG_REFERENCES` |
| Lineage | `SNOWFLAKE.ACCOUNT_USAGE.OBJECT_DEPENDENCIES` and `ACCESS_HISTORY`, joined to `TASK_HISTORY` |

`SNOWFLAKE` and `SNOWFLAKE_SAMPLE_DATA` are left out unless `databases` names them. Each kind of object can be switched off with its `include_` setting. If any statement fails, the run fails, so a missing grant never withdraws the assets it would have read.

## Lineage

- Each database CONTAINS its schemas, and each schema CONTAINS its objects.
- A view, materialised view or dynamic table DEPENDS_ON each object it references, from `OBJECT_DEPENDENCIES`.
- A write in `ACCESS_HISTORY` over the last `lineage_lookback_days` (7 by default) draws a FEEDS edge from each object it read to each object it wrote, with column lineage from the written columns' direct sources. A write a task made is drawn through the task: what it read FEEDS the task, and the task PRODUCES what it wrote.
- A stream's source table FEEDS the stream, a stage FEEDS the pipe that loads it, the pipe PRODUCES its target table, and a task DEPENDS_ON the tasks it runs after.

Only edges between catalogued objects are kept. The account usage views lag by up to three hours, so lineage from recent statements arrives on a later run.

## Required permissions

Create a role for Marmot, grant it read access to what you want catalogued and let it read the account usage views:

```sql
CREATE ROLE MARMOT_READER;
GRANT USAGE ON WAREHOUSE MARMOT_WH TO ROLE MARMOT_READER;
GRANT USAGE ON DATABASE ANALYTICS TO ROLE MARMOT_READER;
GRANT USAGE ON ALL SCHEMAS IN DATABASE ANALYTICS TO ROLE MARMOT_READER;
GRANT REFERENCES ON ALL TABLES IN DATABASE ANALYTICS TO ROLE MARMOT_READER;
GRANT REFERENCES ON ALL VIEWS IN DATABASE ANALYTICS TO ROLE MARMOT_READER;
GRANT MONITOR ON ALL TASKS IN DATABASE ANALYTICS TO ROLE MARMOT_READER;
GRANT MONITOR ON WAREHOUSE MARMOT_WH TO ROLE MARMOT_READER;
GRANT IMPORTED PRIVILEGES ON DATABASE SNOWFLAKE TO ROLE MARMOT_READER;
GRANT ROLE MARMOT_READER TO USER MARMOT;
```

`REFERENCES` shows a table's columns without its rows. Grant `SELECT` instead where you want data queries and previews. Without `IMPORTED PRIVILEGES ON DATABASE SNOWFLAKE`, turn off `include_tags` and `include_lineage`, or the run fails.

## Signing in

On a Marmot with a Snowflake connection, select **Connect to Snowflake**. Marmot signs in with Snowflake OAuth and gives the plugin a fresh access token for each run.

Otherwise, use one of these:

| Method | Settings |
|---|---|
| Key pair | `user` and `private_key`: the user's unencrypted RSA private key in PEM form, whose public key is set with `ALTER USER ... SET RSA_PUBLIC_KEY`. Encrypted keys are refused. |
| Programmatic access token | `token`, from `ALTER USER ... ADD PROGRAMMATIC ACCESS TOKEN` |
| OAuth access token | `token` and `token_type: oauth` |

Workload identity federation is not offered: the SQL API accepts only these credentials, not a cloud provider's identity token.

Set `role` and `warehouse` to choose what statements run as and on; empty, Snowflake uses the user's defaults. `url` points the plugin at a private connectivity address instead of `<account>.snowflakecomputing.com`.

## Data queries

A query must be a single `SELECT` or `WITH` statement, and statements that change anything, or call `SYSTEM$` functions, are refused before they reach Snowflake. Snowflake has no read-only session, so give the role only read privileges: that is the real boundary. Marmot learns which tables a query reads from `EXPLAIN USING JSON`, and a plan with operations the plugin does not recognise, such as an external function, is marked incomplete. Each query starts with a comment naming the Marmot user who ran it, so Snowflake's query history shows who asked.

## Tools

Tools run on a runner whose policy names each one. Every parameter is a plain Snowflake name, written exactly as Snowflake stores it, or a bounded number, and every statement is fixed, so a tool cannot run anything else. A change is planned first and runs only if the object is still as planned. Each change sets the session's `QUERY_TAG` to the task run and identity that asked for it. Tools act only on the databases the pipeline catalogues.

- `suspend_warehouse`, `resume_warehouse`: suspend or resume a warehouse. Each undoes the other.
- `suspend_task`, `resume_task`: stop or restart a task's schedule. Each undoes the other.
- `execute_task`: run a task once now. The plan shows the task's statement; what it changes cannot be undone.
- `refresh_dynamic_table`: refresh a dynamic table now.
- `grant_select`, `revoke_select`: grant or revoke `SELECT` on a table or view for a role. Each undoes the other. The role Marmot uses needs the grant option, or ownership of the table.

Reads, which need no approval but must still be named in the policy:

- `task_run_history`: a task's recent runs with their state and any error. Error text is marked untrusted.
- `warehouse_status`: a warehouse's state, size and running and queued queries.
- `table_query_history`: recent queries that read or wrote a table, with user, role, warehouse and duration, without query text.
