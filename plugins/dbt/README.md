The dbt plugin reads the artifacts dbt writes to a project's `target/` directory, from a local path, an S3 prefix or a Git repository. Each model becomes an asset that depends on the sources, seeds and models it reads, with column lineage parsed from the compiled SQL for supported warehouses, and creates the warehouse table it builds. Sources, seeds and snapshots are filed as the warehouse's own tables. A model that reads an ephemeral model depends on what that one reads, as an ephemeral model has no table.

## Before you start

Generate the artifacts in your dbt project. `manifest.json` is required:

```sh
dbt compile
```

`catalog.json` adds column types and statistics:

```sh
dbt docs generate
```

With run results turned on, `run_results.json` (written by `dbt run`, `dbt test` or `dbt build`) adds each node's last run status, time and failures.

## What the project says of each table

The plugin adds what people wrote in the project to the warehouse table it is about, so agents and people find it beside the table's columns:

| In dbt | In the table's metadata |
|---|---|
| `unique` with `not_null`, and `dbt_utils.unique_combination_of_columns` | The columns that have one row for each value |
| `relationships` | What a column joins to |
| `accepted_values` | The values a column holds, for lists of up to 50 values of at most 40 characters |
| Metrics and semantic models | Each metric's name and description, and how it is worked out where one line of SQL says it in full. Otherwise the line says why that is left out |
| Exposures | Who uses the table: the dashboard or application and its owner |
| `meta.owner` or `meta.owners`, else the owner of the node's group | Who owns the table |

A test that failed, is disabled or has a `where` that leaves out filled rows adds nothing. Neither does a test of the project's own that takes the name of a built-in one. A `relationships` test that runs from a key to the column pointing at it is left out too, and so are tests that run both ways between two columns when no test or contract says which is the key.

The plugin reads test results from `run_results.json` when the file is there, and keeps the day each test last passed. Without a result, a test counts as what its author holds true, unless its severity is `warn` or it allows some failures. In a snapshot, columns count as a key only once their tests have passed, as a snapshot keeps many rows for each thing it follows. `dbt docs generate` and `dbt compile` replace `run_results.json` with results that say nothing about the tests. To keep the results, generate the catalog without compiling again:

```sh
dbt build
dbt docs generate --no-compile
```

Foreign keys that the warehouse declares stand beside those from dbt. One that both have is listed once, as declared. Turn off **Facts about tables** (`include_facts`) to leave all of this out.

## Naming

A model is named by the database and schema it is built into and its own name, for example `mrn://asset/model/dbt/analytics.marts.orders`. Set `zone` to tell two dbt projects apart.

The warehouse tables dbt reads or builds belong to the warehouse's own plugin, so they use its name: `<database>.<schema>.<table>`, or `<schema>.<table>` for MySQL, ClickHouse, SingleStore, Spark and Glue. A source is named by its `identifier` where it has one. A source that is a view needs `catalog.json` to be filed as a view. Set `target_zone` to the Marmot zone of that warehouse, for example `prod-snowflake`, so those tables merge with the ones the warehouse plugin catalogues.

On Databricks, the tables are filed under Databricks and not under Unity Catalog, so they stay apart from those the Databricks and Unity Catalog plugins catalogue. On Athena, they are filed under Athena, while the Athena plugin files them under Glue.

## Sources that moved to another name

Earlier versions filed a source that has an `identifier` under its dbt name. It is now a new asset, and the old one isn't moved, as the warehouse may have another table of that name. The first run removes the old asset when no other pipeline describes it and nobody added a description, an owner or anything else to it in Marmot. If people did, it stays and the run's warning names it: [merge it](https://marmotdata.io/docs/MRNs#merge-two-assets) into the new asset to move what they wrote.
