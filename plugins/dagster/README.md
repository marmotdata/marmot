The Dagster plugin reads jobs, their ops and software-defined assets through the webserver's GraphQL endpoint at `{host}/graphql`, so it works against open source Dagster and Dagster+. For Dagster+, set `token` to a Dagster+ API token and the plugin sends it as the `Dagster-Cloud-Api-Token` header.

A job is named after itself, with its schedules, sensors and a summary of recent runs as metadata. An op is named by its job and op handle, for example `mrn://asset/task/dagster/etl_job.load`. A software-defined asset is named by its asset key joined with `/`, and a `TableSchema` metadata entry becomes its columns. Dagster's implicit asset jobs (named with a leading `__`) are skipped. Set `zone` when you catalogue more than one Dagster deployment, for example `mrn://asset/pipeline/dagster@prod/etl_job`.

## Lineage

Jobs contain their ops, ops depend on the ops feeding their inputs, assets feed the assets built from them, and a job produces every asset it materialises. When an asset names a warehouse table and its compute kind is Snowflake, BigQuery, Postgres or DuckDB, the asset also produces that table, named `<database>.<schema>.<table>` as the warehouse's own plugin names it.

An asset with `dagster/column_lineage` metadata carries its column lineage on the edges from its upstream assets. The lineage recorded by the latest materialisation is used when there is one, since integrations such as dagster-dbt only record it there; otherwise the asset definition's is.

## Run errors

Each job's newest three failed runs carry the error of the first step that failed, read from the run's event log.

## Required permissions

Discovery, the read tools and the trigger only read: open source Dagster lets anyone who can reach the webserver do that, and on Dagster+ the Viewer role covers it. Tools that change Dagster act only on the jobs listed under `tools.jobs`, which is empty unless you set it, and on those jobs' runs, schedules and sensors. On Dagster+ the token then needs the Launcher role or higher for those code locations.

A run launched or re-executed by a tool is queued like one launched from the Dagster UI, so it starts only when the instance's run coordinator starts it: with the default queued coordinator, the `dagster-daemon` must be running. Schedules and sensors that a tool starts also need the daemon to tick. Dagster filters runs by job name only, so the run tools and the trigger also see runs of a job with the same name in another code location.
