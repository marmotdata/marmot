# cloudrun fake

The cloudrun plugin talks to the Cloud Run Admin API v2 through `google.golang.org/api/run/v2` with `endpoint` set, so the test points it at WireMock (`wiremock/wiremock:3.13.2`, Apache-2.0) serving declarative mappings. There is no Cloud Run emulator.

Source of truth: the Cloud Run Admin API v2 discovery document, `https://run.googleapis.com/$discovery/rest?version=v2`, revision `20261023`, as vendored in `google.golang.org/api@v0.311.0/run/v2/run-api.json` (the client the plugin is built with). Response bodies use only fields that document defines for `GoogleCloudRunV2Service`, `GoogleCloudRunV2Job` and `GoogleCloudRunV2Execution`.

| Mapping | Documented method | Request |
|---|---|---|
| `fixture/mappings/services.json` | `run.projects.locations.services.list` | `GET /v2/projects/e2e-project/locations/-/services` |
| `fixture/mappings/jobs.json` | `run.projects.locations.jobs.list` | `GET /v2/projects/e2e-project/locations/-/jobs` |
| `fixture/mappings/executions.json` | `run.projects.locations.jobs.executions.list` | `GET /v2/projects/e2e-project/locations/europe-west2/jobs/nightly-export/executions` |
| `fixture/mappings/zz-catch-all.json` | none | anything else returns 599, so nothing passes through |

`fixture/remove/` and `fixture/break/` hold higher-priority mappings the test posts to `/__admin/mappings` for the removal step and for `E2E_BREAK_FIXTURE=1`.
