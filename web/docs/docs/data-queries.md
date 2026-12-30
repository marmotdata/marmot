---
title: Data queries
description: How Marmot runs read-only SQL against your sources for people and agents, what it checks first, what it keeps and which sources can answer.
---

# Data queries

Data queries let people and agents run read-only SQL against a catalogued source through Marmot. Marmot checks who is asking before anything runs and records every query in the [query audit](query-audit.md).

## How a query runs

1. A person in [Query](query-data.md), an agent over [MCP](MCP/index.md) or a script with the [CLI](cli.md) sends a statement and names a source.
2. Marmot checks the caller holds `assets:query`. A caller without it is refused before the statement reaches the source.
3. The source's plugin plans the statement and refuses anything that isn't a single read. PostgreSQL runs it inside a read-only transaction that's always rolled back; DuckDB opens its file read-only with external access turned off.
4. The plugin runs the statement with the source's own credentials and returns the rows, up to the row limit.
5. Marmot returns the rows alongside what the catalog knows about each table read: its owners, description and which columns hold personal data.

Marmot doesn't keep the rows, except those [Ask Marmot](ask-marmot.md#conversations-and-privacy) reads for a conversation. The query audit records the statement, who ran it, the tables it read, how many rows came back and the outcome.

The source's own permissions are still the hard boundary. Give the pipeline a database user that can only read what people may query.

## Which sources can answer

A source answers queries when its plugin supports querying and its pipeline has **Let agents and people query this source** turned on under **Answer queries**. Plugins that support it are marked **Supports querying** when you add a source, such as PostgreSQL, MySQL, Google BigQuery, ClickHouse, Trino and DuckDB.

Turning querying on for a pipeline needs `access:manage`. Under the same section, **Refresh the catalog when queried** updates a table's details when a query reads it, at most hourly.

A source Marmot can't reach, such as a database on a private network, can still answer queries: run its plugin inside that network and it [serves queries](Populating/serve-queries.md) over a connection it opens to Marmot.

## Tables Marmot checks by itself

[What Marmot works out by itself](what-marmot-works-out.md) says what these checks are part of.

After each successful pipeline run, Marmot counts what a source's tables hold, so that Ask Marmot, agents and MCP clients know which values a status takes, which columns are often empty and which tables join before they write a query. It does so for every source that answers queries, with the pipeline's own connection, and never makes a source answer queries by itself. After an upgrade from a release without these counts, the pipelines whose sources already answer queries are counted from their next run on, and the others never.

To keep Marmot from counting in a source, edit its pipeline and turn off **Let Marmot count what the tables hold** under **Answer queries**. What was counted there is then deleted. Anyone who may edit the pipeline can turn it off, and turning it on again needs `access:manage`. To do it with the API, read the pipeline, set `check_tables` and send it back:

```bash
curl -s https://marmot.example.com/api/v1/ingestion/schedules/<pipeline-id> \
  -H "X-API-Key: ${MARMOT_API_KEY}" | jq '.check_tables = false' |
curl -X PUT https://marmot.example.com/api/v1/ingestion/schedules/<pipeline-id> \
  -H "X-API-Key: ${MARMOT_API_KEY}" \
  -H "Content-Type: application/json" -d @-
```

It works for PostgreSQL, TimescaleDB, CockroachDB, MySQL, MariaDB, ClickHouse, DuckDB, SQLite and Google BigQuery sources that answer queries. For BigQuery it reads at most 1 GB a day for each pipeline, so two pipelines of one Google Cloud project may read 1 GB each, and a pipeline that's deleted and made again starts anew. BigQuery itself refuses a statement that would read more than Marmot allowed for it, and a table with row-level access policies isn't counted, since BigQuery doesn't say beforehand what reading it costs. Trino sources aren't checked, since Marmot can't tell how much a Trino query will read, nor are those of Snowflake and other warehouses that bill by use. Marmot starts with the tables that were queried most in the last 30 days, then takes those that most foreign keys point to, that most views, models and dashboards are built from and that have the most rows. For each it counts:

- how many rows have no value in each column. A query's result says it only when the query read all rows of the table, since the share says nothing of some of them;
- the first and last value of up to four columns that name a period or a day, such as `report_year` or `sold_on`. A year that ends in the next, such as `2019/2020` or `2019-20`, counts as one. When a query asks for a period past them, its result says so, with the day Marmot read them. A column of days still to come, or one named after what a thing is due, planned, started, built or valid from, such as `due_date`, isn't about the period of the row and has none. Neither has a column that ends more than a year ahead, or begins before 1700 or on a day that stands for none, such as 1900-01-01;
- the values of up to five columns whose name ends in a word for a category, such as `order_status` or `currency`, or whose type lists its values, when there are at most 50. A value is kept only if at least 10 rows share it. The values of a column whose name has letters other than A to Z, such as `état`, aren't listed.

The statement that lists the values of such a column also adds up as many as six number columns by year, or by month where there are fewer than eight whole years. Where the rows with one value come to the same as all others together, or as those with another value, Marmot says so, such as `Where kind is "total", tonnes adds up to the same as all other values of kind together, in 13 of 13 years`. Rates, shares, averages, indices and prices aren't added up, which Marmot tells by a column's name and by the unit or the words of its description. It compares columns by what they hold and not only by what they're called: up to five more, those with the fewest different values in 10,000 rows of the table and at most 200 in all, but none whose name speaks of a person. That takes up to six statements more for a table with a period and number columns, or two for BigQuery. The values of those columns aren't listed, and one is told only when its rows add up to the same as others. A total kept beside its parts and rows filed twice look like that, and a query that adds both up gets that line beside its result. Marmot tells it only when at least eight whole periods agree and the odds of chance doing it are below one in a million million, so it misses short tables, small counts and sums that hardly change. Whether the rows are there twice is for you to say.

This counts as known only when something says that one of the figures adds up: its name, such as `orders` or `cost`, its description, or a unit or currency column with units such as `kg`. For a figure called `value` that nobody has described, it's a guess: people see it on the table's page, and Ask Marmot, agents and MCP clients aren't told. Someone who can edit the table can press **That's right** to have them told, or **Not right** to turn it off.

A table with more than 5 million rows isn't counted. Marmot reads only the first and last value of its periods, and only where the source says beforehand that an index gives them. It then adds up the last 12 whole periods of one column if the source says that takes no more than 1 GB, and says that it read no others.

The values of a column whose source declares them aren't listed by a query: Marmot reads them from the catalog and says that they're declared, whether `check_tables` is on or off. That covers enums and `CHECK (status IN (...))` constraints of PostgreSQL and enums of MySQL, MariaDB, ClickHouse and DuckDB.

In PostgreSQL and TimescaleDB sources, Marmot also looks for joins that no foreign key declares. Where a column's name suggests that it refers to another table, such as `customer_id`, it counts how many of its values are found there. The values are compared inside the database, and only the numbers leave it and are kept. This covers tables about people too, but never a table or column that's marked as sensitive, by a tag, a glossary term or a word such as "confidential" or "do not share" in its description. A table whose description only says what it's about, such as "one row for each address", and a column that's only named like something sensitive, such as `email`, may be compared too, and still only numbers leave the database; mark them as sensitive to keep them out. A join is shown to Ask Marmot, agents and MCP clients only for people who can see both tables, and one that the source already declares isn't repeated. A run counts joins in the time left after the counts above, with at most 20 statements for one table and 400 for the source in a day, however often its pipeline runs. Joins of a table that people query through Marmot are counted again each day, and all others after 30 days. Joins counted 30 days ago or more go first, so that none is dropped for want of a turn, then columns it has never counted, then those counted longest ago. In a large source every column has its turn over several runs. A count that the database refuses is tried again a day later, and one that takes too long after 30 days. A column whose name doesn't say which table it refers to, such as `created_by`, is looked up by its values when it holds UUIDs, and such columns get at most a quarter of a run's statements while others wait. It's told only when no other table shares those UUIDs, so in a source with more than about 20 tables that each have UUIDs of their own, where Marmot can't ask them all, a column such as `created_by` isn't told. Up to 5,000 tables of a source with 500,000 columns in all are looked at.

In PostgreSQL sources, Marmot also reads the server's own counters of how often each table is scanned. Ask Marmot, agents and MCP clients are then told, for whole months that are over, whether the source counted reads of a table or none. They get no figure, day or name. A read may be by a person, a job or an update that looks up rows. Marmot says that no read was counted only if it watched for the whole month and nothing could have been missed. So it doesn't say that where the server has a replica or a replication slot, in databases with TimescaleDB or Citus, where a role or database has `track_counts` set, after the counters were reset, or when somebody may have read the table while Marmot was counting it. PostgreSQL 14 and earlier can hold back the counts of an idle session. There, Marmot says that no read was counted only while nobody else is connected to the database, or if you grant the pipeline's login `pg_read_all_stats`, so that it can see how long other sessions have been idle. Three reads can't be seen: one on a replica that's fed only from archived logs, one of a single row by its physical address (`ctid`), and one that its transaction kept open for more than a day, unless the login has that grant. A query that needs no row of the table, such as one for a day that no partition holds, isn't a read. Nothing is said of a table that's closed or marked as sensitive.

When several tables of one name fit a search by name equally well, one that no read was counted of goes after the others, and one tagged `deprecated` goes last. A table never goes below one of another name for it. A table with an owner, a glossary term or a knowledge entry in force isn't moved for want of reads, so give a table that's right but rarely read an owner. A table of which Marmot doesn't know whether it's read stays where it is. The order doesn't change for people browsing without an account, or where Elasticsearch answers the search.

For the counts of empty values and categories, a table or column that's marked or recognized as sensitive is never read. In a table about customers, users, members, contacts or employees by its name, such as `customer_orders`, or that holds people by its columns, such as a first name, a date of birth or the occupant of a bed, only columns that name a category, such as `status`, `type` or `plan`, are read, and a value is kept only if at least 50 rows share it and it's made of common words, so that `paid` is kept and `with Dave` isn't. A table whose name says that it's about health, pay, staff matters or other people, such as `patients`, isn't read at all. Values that speak of violence, addiction, disease, pregnancy, sexual matters, religion, origin, party or asylum are only counted among the others in every table. Marmot goes by names and by lists of words, which don't know every subject or language, so tag a table or a column as sensitive when its name doesn't say so. A name is only a hint, which changes for Marmot when somebody renames the table, while a tag holds until it's taken off. That matters most for a table with nothing but an ID, a status and a type, such as `cases`: its values are listed unless you tag it. The tag `pii` marks a whole table, and the **Personal data** switch in the panel of a column marks that column. What was counted is no longer shown once a column is marked, changes type or goes, and is deleted at the latest by the next run. Turning `check_tables` or `queryable` off, renaming the pipeline or deleting it deletes what was counted in its tables at once. A paused pipeline keeps it. Every count carries its source and the day it was made and is dropped after 60 days. Anyone with an account who can see the table can see them; [people browsing without one](Configure/anonymous-access.md) can't.

Marmot can take a table to be about people when it isn't, such as one of user agents or one called `medical_devices`. An administrator can then select **Not about people** on the table's page. The next run counts its columns, and what Marmot kept from outside models and public pages only for that reason may go to them. A tag, glossary term or description that marks the table still holds it back, and so does a name that says the data is sensitive, such as `pii_export`, or speaks of secrets or bank accounts, such as `app_secrets`, and a column that's marked or whose own name says that it's personal, such as `email`. It also covers the table's partitions, but not views or copies. It ends when the table gets another name or a new column that suggests people, such as `first_name`, and **Undo** takes it back.

ClickHouse Cloud and CockroachDB Cloud can bill by use. Marmot counts there as in any other database, within the bounds below and without a limit on what it costs, so turn the counting off where you don't want to pay for it.

Between counts, Marmot lets go of a DuckDB or SQLite file, so another program can write to it. When another program holds the file, the source isn't counted until the next pipeline run.

A partitioned PostgreSQL table is checked as one table, and its partitions aren't checked on their own. A PostgreSQL or TimescaleDB table isn't counted when row-level security applies to Marmot's login, since a count of the rows it sees would be wrong, or when its indexes, check constraints, partition key or statistics use a function that somebody made in the database, since the database would run that function as Marmot's login. Functions that came with PostgreSQL or an extension are fine. A table that somebody is changing at that moment, such as by adding an index, waits for the next run. Someone who owns a table with partitions or child tables and changes it at the right moment can still have a function of theirs run as Marmot's login, so give that login access only to what Marmot should read. ClickHouse tables that keep several versions of a row, such as those of ReplacingMergeTree, aren't checked.

PostgreSQL counts for itself how often each table is scanned. Marmot reads those counters once a day in PostgreSQL and TimescaleDB sources, and before and after its own statements so that it can leave out its own scans. Half of the time then goes to the tables that are used most, and half to those that waited longest, so that every table has its turn. The counters are one number for each table. They don't say who used it or how, and Marmot shows them to nobody and deletes them with everything else it counted. Marmot never says that a table is unused if it reads the source less often than once a week.

| Bound | Value |
| --- | --- |
| Tables in one run | 20; those never checked go first, then those not checked for longest |
| Tables in one source | 200 |
| Tables in one PostgreSQL or TimescaleDB source | 200 a day, with at most 20 seconds for each table in a run |
| How often a table is checked | At most once a day, or about once a month if nobody queries it. In PostgreSQL and TimescaleDB, about once a week if it's used there and nobody queries it through Marmot |
| Statements at a time | One, stopped after 10 seconds |
| Time for one run | 5 minutes |
| Rows in a table | 5 million |
| Read from one BigQuery source in a day (UTC) | 1 GB |

The **Schema** tab of a table shows all of this on the columns, beside the keys that the source declares. If Marmot never counted the table, it says why. It also shows the columns that a dbt test found to hold one row for each value, with the day the test last passed, and the columns that a dbt test found to point to another table. A column that other tables point to lists them, with the columns they join on and whether that is declared, tested or counted. A join that may be chance is marked as [a guess](what-marmot-works-out.md#facts-and-guesses), with **That's right** beside it. When something Marmot counted or a test showed isn't right, open the column and select **Not right**, which needs `assets:manage`. Nobody is told that line any more, neither people nor Ask Marmot, agents or MCP clients, and it stays off when the table is counted again, until the column gets another type. The column then says who turned it off and has an **Undo**. The **Metadata** tab still lists the keys as dbt sent them, except for people who read without signing in. With the API, `DELETE /api/v1/assets/table-facts/{id}/{line}` turns a line off by the `id` it has in the asset's `column_facts`, `joins`, `tested_keys` or `table_facts.references`, and `PUT` turns it on again.

The statements are in the [query audit](query-audit.md) with `marmot` as the caller, and don't count towards a table's use. In the database they can be told apart too:

| Source | How Marmot's own statements show |
| --- | --- |
| PostgreSQL, TimescaleDB, CockroachDB | `application_name` is `marmot-counting` |
| MySQL, MariaDB, ClickHouse | They start with `/* Marmot: counting for the catalog */` |
| BigQuery | The job has the label `marmot-identity` with the value `marmot` |

## Permissions

| Permission | Lets you | Held by default by |
| --- | --- | --- |
| `assets:query` | Run queries against every queryable source | `admin`, `analyst` |
| `access:view` | Read everyone's queries in the query audit | `admin` |
| `access:manage` | Choose which pipelines answer queries, and cancel anyone's running query | `admin` |

Everyone can see and cancel their own queries. To let someone query, give them the `analyst` role; see [users and access](Configure/access-control.md).

When a query is refused, **Request access** sends the request to everyone who can manage users or service accounts.

## Limits

These are set under `query` in the [configuration](Configure/index.md#data-queries):

| Setting | Default | What it does |
| --- | --- | --- |
| `query_timeout` | 60 seconds | How long a query may run before it's cancelled |
| `max_rows_default` | 1,000 | Rows returned when the caller doesn't ask for a limit |
| `max_rows_cap` | 10,000 | The most rows any query can return |

A statement can be at most 256 KB long, however it is sent. A longer list of values belongs in a table that the statement joins.

A result cut off at the limit is marked as truncated. Set `query.enabled: false` to turn data queries off.

## Limitations

- Statements must be a single read. Writes, DDL and multiple statements are refused.
- A query reads one source. To join across sources, join in a warehouse source that already holds both.
- In open source Marmot, `assets:query` covers every queryable source. Per-table and per-source access is part of [Marmot Cloud](Cloud/access-control.md).

## Next steps

- [Query your data](query-data.md): run, save and export a query.
- [Query audit](query-audit.md): see who queried what.
- [Serve queries from your network](Populating/serve-queries.md): answer queries from a source Marmot can't reach.
