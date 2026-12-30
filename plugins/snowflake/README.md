The Snowflake plugin catalogues a Snowflake account: databases, schemas, tables, views and their columns, stages, Snowpipe pipes, streams, tasks, user-defined functions, stored procedures and warehouses. Object and column tags become metadata. Lineage comes from the account usage views: views and dynamic tables depend on what they reference, writes in the access history feed the objects they wrote, down to columns and through the task that made them, and stages, pipes, streams and tasks link to what they load, read or run after.

Everything goes through the [SQL API](https://docs.snowflake.com/en/developer-guide/sql-api/index), one fixed statement at a time, so the plugin needs no driver and nothing but HTTPS to your account. If any statement fails, the run fails, so a missing grant never withdraws the assets it would have read. Foreign keys are the exception: when they cannot be read the run goes on without them and logs a warning. Only edges between catalogued objects are kept, and the account usage views lag by up to three hours, so lineage from recent statements arrives on a later run.

Each table's metadata lists its foreign keys under `foreign_keys`: the columns of each key, and the table and columns it references, with the database when it is another one. A table with more than 50 keys lists the first 50 by name and gives the total as `foreign_key_count`. Snowflake does not enforce these keys, but they say how the tables join.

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
GRANT MONITOR EXECUTION ON ACCOUNT TO ROLE MARMOT_READER;
GRANT ROLE MARMOT_READER TO USER MARMOT;
```

`MONITOR EXECUTION` lets the role read the run history of tasks it does not own, which the task run history tool and the failed task trigger read; leave it out if you use neither. `REFERENCES` shows a table's columns without its rows. Grant `SELECT` instead where you want data queries and previews. Snowflake has no read-only session, so the role's privileges are the real boundary on data queries; each one starts with a comment naming the Marmot user who ran it, so Snowflake's query history shows who asked.

The SQL API accepts a key pair, a programmatic access token or an OAuth access token, not a cloud provider's identity token, so workload identity federation is not offered. Tool changes set the session's `QUERY_TAG` to the task run, chat turn or MCP call and identity that asked for them.

## Naming

Objects are named `database.schema.object`, exactly as Snowflake stores the names and lower-cased by the MRN, for example `mrn://asset/table/snowflake/analytics.raw.orders`. Databases and warehouses take their name alone. A function or procedure carries its argument signature, since Snowflake overloads them, for example `mrn://asset/function/snowflake/analytics.etl.to_cents(amount-number)`. Dynamic, external, event and Iceberg tables are tables, and materialised views are views, with the kind in `object_type`. Set `zone` to a short name such as `prod-eu` when you catalogue more than one account.
