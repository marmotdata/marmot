The dbt Cloud plugin reads a dbt Cloud account through its Administrative API. It catalogues each project, its deployment environments and their jobs. For each environment it downloads `manifest.json`, `catalog.json` and `run_results.json` from the latest successful run. From them it makes the same models, sources, seeds and lineage as the dbt plugin makes from a local `target/` directory. Each job gets lineage to the models its latest successful run built.

## Before you start

Create a service token in dbt Cloud under **Account settings > Service tokens**:

| What you use | Permission set |
|---|---|
| Discovery | Job Viewer, or Read-Only, on the projects to catalogue |
| The job tools that trigger, cancel and retry runs | Job Runner, or Job Admin, on those projects |

Note your account ID, the number after `/accounts/` in dbt Cloud URLs, and your access URL from **Account settings**. The access URL is `https://cloud.getdbt.com` for the North America multi-tenant region. Other regions and cell-based accounts have their own, such as `https://emea.dbt.com`, `https://au.dbt.com` or `https://ab123.us1.dbt.com`.

The access URL must use `https`. Plain `http` is accepted only for an address on the machine that runs the plugin.

dbt Cloud offers no OAuth sign-in for its API, so the plugin signs in with the service token.

## What it discovers

| Asset | Type | Name in the MRN |
|---|---|---|
| Project | `Project`, provider dbt Cloud | `<account_id>.<project_id>` |
| Deployment environment | `Environment` | `<account_id>.<environment_id>` |
| Job | `Job` | `<account_id>.<job_id>` |
| Model | `Model`, provider DBT | `<database>.<schema>.<alias or name>`, as the dbt plugin names it |
| Table or view a model builds, source, seed | the warehouse's type and provider | the warehouse plugin's own name, as the dbt plugin names it |

For example, a job is `mrn://asset/job/dbt-cloud/12345.67890` and a model is `mrn://asset/model/dbt/analytics.marts.orders`. Development environments are left out because they have no jobs or runs.

Lineage runs from a project to its environments and from an environment to its jobs (`CONTAINS`), and from a job to each model its latest successful run built (`PRODUCES`). The models carry the dbt plugin's `DEPENDS_ON` and `CREATES` lineage, column lineage included.

Model, source and seed metadata matches the dbt plugin's. `project_name` holds the dbt Cloud project's name and `environment` holds the environment's name.

## Which run is read

An environment's `manifest.json` comes from the latest successful run of one job, chosen in this order:

1. The first job in `artifact_job_ids` that belongs to the environment and has a successful run.
2. The project's documentation job, set under **Project settings > Artifacts**.
3. The job whose latest successful run is the newest. CI jobs are skipped because they build each pull request into a schema of its own.

`catalog.json` comes from the same run when it generated docs, or else from the newest latest successful run that did. With `include_catalog` on and no run that generated docs, models have no catalog fields.

`run_results.json` comes from the same run as the manifest and is read only with `include_run_results` on. It adds each model's last run status, as the dbt plugin does, and `last_run_execution_time` changes on every run. Each job's `PRODUCES` lineage comes from its own latest successful run.

Set `artifact_job_ids` to your production build job when several jobs run in one environment. Otherwise the run that is read can move between jobs, and a job that compiles only some models leaves the rest without compiled SQL.

## Naming the warehouse

Set `target_zone` to the Marmot zone of the warehouse the environments build into, such as `prod-snowflake`, so the tables merge with the ones the warehouse plugin catalogues. Set `zone` to tell two dbt Cloud accounts apart. When environments build into different warehouses, run one pipeline per warehouse with `environment_ids`.

## Removal

A pipeline that stops seeing an asset withdraws it. A deleted job or a model that leaves the manifest is withdrawn on the next run. So are an environment's models when it has no successful run left, since dbt Cloud keeps run history for a limited time.

A run that cannot read a project, an environment, a job list or an artifact fails, and leaves the catalog as it was. A run that wrote no `run_results.json` leaves its job without `PRODUCES` lineage.

## Tools

Tools run only in a runner that allows them. The reads need nothing beyond the token's permissions and stay within `project_ids` and `environment_ids`:

| Tool | What it returns |
|---|---|
| `get_run` | A run's status, timing, trigger, Git commit and each step's status |
| `get_run_step_logs` | The last lines of the failed steps' logs, or of a step you name |
| `list_job_runs` | A job's most recent runs |

The writes act only on jobs listed in the runner's `tools.job_ids`. Each is planned first, and refused when the job or run has changed since:

| Tool | What it does | Refused when |
|---|---|---|
| `trigger_job_run` | Starts a run with the job's saved settings, with the task run in its cause | a run of the job is queued or running |
| `cancel_run` | Cancels a queued or running run | the run has finished |
| `retry_failed_run` | Retries a failed run from the point of failure | the run did not fail, is not the job's latest run or dbt Cloud reports it cannot be retried |

None of them can be undone. A run spends warehouse time and changes the tables it builds.

## Triggers

`run_failed` polls the account's newest failed runs, every 60 seconds by default, and reports each run that fails after the watch starts in the projects and environments the config covers. Each event names the run's job and environment. `job_ids` narrows it to some jobs.
