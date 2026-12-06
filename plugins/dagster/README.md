The Dagster plugin reads jobs, their ops and software-defined assets through the webserver's GraphQL endpoint at `{host}/graphql`, so it works against open source Dagster and Dagster+. For Dagster+, set `token` to a Dagster+ API token and the plugin sends it as the `Dagster-Cloud-Api-Token` header.

A job is named after itself, with its schedules, sensors and a summary of recent runs as metadata. An op is named by its job and op handle, for example `mrn://asset/task/dagster/etl_job.load`. A software-defined asset is named by its asset key joined with `/`, and a `TableSchema` metadata entry becomes its columns. Dagster's implicit asset jobs (named with a leading `__`) are skipped. Set `zone` when you catalogue more than one Dagster deployment, for example `mrn://asset/pipeline/dagster@prod/etl_job`.

## Lineage

Jobs contain their ops, ops depend on the ops feeding their inputs, assets feed the assets built from them, and a job produces every asset it materialises. When an asset names a warehouse table and its compute kind is Snowflake, BigQuery, Postgres or DuckDB, the asset also produces that table, named `<database>.<schema>.<table>` as the warehouse's own plugin names it.

An asset with `dagster/column_lineage` metadata carries its column lineage on the edges from its upstream assets. The lineage recorded by the latest materialisation is used when there is one, since integrations such as dagster-dbt only record it there; otherwise the asset definition's is.
