The dbt Cloud plugin reads a dbt Cloud account through its Administrative API and catalogues each project, its deployment environments and their jobs. For each environment it downloads `manifest.json`, `catalog.json` and `run_results.json` from the latest successful run and makes from them the same models, sources, seeds and lineage, column lineage included, as the dbt plugin makes from a local `target/` directory. Each project contains its environments and each environment its jobs, and each job produces the models its latest successful run built. Development environments are left out because they have no jobs or runs.

## Before you start

Create a service token in dbt Cloud under **Account settings > Service tokens**, with the Job Viewer or Read-Only permission set on the projects to catalogue, and Job Runner or Job Admin for the tools that trigger, cancel and retry runs. Note your account ID, the number after `/accounts/` in dbt Cloud URLs, and your access URL from **Account settings**: `https://cloud.getdbt.com` for the North America multi-tenant region, and its own address for other regions and cell-based accounts, such as `https://emea.dbt.com` or `https://ab123.us1.dbt.com`.

## Which run is read

An environment's `manifest.json` comes from the latest successful run of the first artifact job that belongs to the environment and has one; else of the project's documentation job, set under **Project settings > Artifacts**; else of the job whose latest successful run is newest, skipping CI jobs, which build each pull request into a schema of its own. Without an artifact job the run read can move between jobs, and a job that compiles only some models leaves the rest without compiled SQL.

`catalog.json` comes from the same run when it generated docs, or else from the newest latest successful run that did; with no such run, models have no catalog fields. `run_results.json` comes from the same run as the manifest.

## Naming

Projects, environments and jobs are named `<account_id>.<id>`, for example `mrn://asset/job/dbt-cloud/12345.67890`. Models, sources, seeds and the tables models build are named as the dbt plugin names them, such as `mrn://asset/model/dbt/analytics.marts.orders`, with tables under the warehouse plugin's own name. Set `target_zone` so they merge with the tables the warehouse plugin catalogues, and when environments build into different warehouses, run one pipeline per warehouse.

A source is named by its `identifier` where it has one. A source that is a view needs `catalog.json` to be filed as a view. Snapshots are not catalogued.

## Sources that moved to another name

Earlier versions filed a source that has an `identifier` under its dbt name. It is now a new asset, and the old one isn't moved, as the warehouse may have another table of that name. The first run removes the old asset when no other pipeline describes it and nobody added a description, an owner or anything else to it in Marmot. If people did, it stays and the run's warning names it: [merge it](https://marmotdata.io/docs/MRNs#merge-two-assets) into the new asset to move what they wrote.

## Limits

Unlike the dbt plugin, this one does not add what a project's tests, metrics, exposures and owners say of each table.

dbt Cloud keeps run history for a limited time, so an environment with no successful run left loses its models at the next run. A run that wrote no `run_results.json` leaves its job without lineage to the models. A run that cannot read a project, an environment, a job list or an artifact fails and leaves the catalog as it was.
