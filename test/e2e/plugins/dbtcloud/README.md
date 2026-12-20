# dbtcloud fake

The dbtcloud plugin talks to the dbt Cloud Administrative API at its `access_url`, so the test points it at WireMock (`wiremock/wiremock:3.13.3`, Apache-2.0) serving declarative mappings. There is no dbt Cloud emulator and no free account to test against.

Source of truth: the published OpenAPI documents `openapi-v2.yaml` and `openapi-v3.yaml` in https://github.com/dbt-labs/dbt-cloud-openapi-spec (commit `de8a128`, read 2026-12-19), which the dbt Cloud API reference renders. Response bodies use the `{status, data, extra}` envelope and only fields those documents define for `ProjectResponse`, `EnvironmentV3Response`, `HumanReadableJobDefinitionResponse` and `RunResponse`. Every mapping requires `Authorization: Token e2e-dbt-cloud-token`.

| Mapping | Documented operation | Request |
|---|---|---|
| `projects.json` | v3 List Projects | `GET /api/v3/accounts/1001/projects/?limit=100&offset=0` |
| `environments.json` | v3 List Environments | `GET /api/v3/accounts/1001/projects/2001/environments/?limit=100&offset=0`: Production (deployment) and Development (development) |
| `jobs.json` | v2 List Jobs | `GET /api/v2/accounts/1001/jobs/?limit=100&offset=0&project_id=2001`: Nightly build (4001, the project's docs job), Hourly orders (4002), CI check (4003, `job_type` ci) |
| `runs-job-4001.json`, `runs-job-4002.json` | v2 List Runs | `GET /api/v2/accounts/1001/runs/?job_definition_id=<id>&status=10&order_by=-id&limit=1`: runs 5001 (docs generated) and 5002 |
| `artifact-*.json` | v2 Retrieve Run Artifact | `GET /api/v2/accounts/1001/runs/<run>/artifacts/<name>`, served from `fixture/files/artifacts` |
| `zz-catch-all.json` | none | anything else returns 599; it has a fixed id and the test fails on any request it answered |

The artefacts for run 5001 are the dbt plugin's e2e artefacts (`test/e2e/plugins/dbt/fixture/target`, dbt 1.9 for a postgres project), copied so the two tests can be compared. `run_results_hourly.json` is the same run results cut to `stg_orders` and its test, as a `dbt build --select stg_orders` writes.

`fixture/remove/` and `fixture/break/` hold higher-priority mappings the test posts to `/__admin/mappings`: removal drops the hourly job from the job list, and break (`E2E_BREAK_FIXTURE=1`) renames the project.

The CI job's runs are never requested, because the plugin skips CI jobs when it picks artefacts and lineage. The job tools and the `run_failed` trigger are not run here: Marmot runs tools and triggers only from a runner. The plugin's unit tests run them over the wire protocol against an in-process fake of the same API.
