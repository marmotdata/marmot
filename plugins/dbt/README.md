The dbt plugin reads the artifacts dbt writes to a project's `target/` directory, from a local path, an S3 prefix or a Git repository. Each model becomes an asset that depends on the sources, seeds and models it reads, with column lineage parsed from the compiled SQL for supported warehouses, and creates the warehouse table it builds. Sources and seeds are filed as the warehouse's own tables.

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

## Naming

A model is named by the database and schema it is built into and its own name, for example `mrn://asset/model/dbt/analytics.marts.orders`. Set `zone` to tell two dbt projects apart.

The warehouse tables dbt reads or builds belong to the warehouse's own plugin, so they use its name: `<database>.<schema>.<table>`, or `<schema>.<table>` for MySQL, ClickHouse, SingleStore, Spark and Glue. A source is named by its `identifier` where it has one. A source that is a view needs `catalog.json` to be filed as a view. Set `target_zone` to the Marmot zone of that warehouse, for example `prod-snowflake`, so those tables merge with the ones the warehouse plugin catalogues.

On Databricks, the tables are filed under Databricks and not under Unity Catalog, so they stay apart from those the Databricks and Unity Catalog plugins catalogue. Snapshots are not catalogued.
