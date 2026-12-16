# cloudrun fake

The cloudrun plugin talks to the Cloud Run Admin API v2 through `google.golang.org/api/run/v2` with `endpoint` set, so the test points it at WireMock (`wiremock/wiremock:3.13.2`, Apache-2.0) serving declarative mappings. There is no Cloud Run emulator.

Source of truth: the Cloud Run Admin API v2 discovery document, `https://run.googleapis.com/$discovery/rest?version=v2`, revision `20261113` (https://github.com/googleapis/google-api-go-client/blob/main/run/v2/run-api.json, read 2026-12-08), and https://docs.cloud.google.com/run/docs/reference/rest/v2/projects.locations.services/list. Response bodies use only fields that document defines for `GoogleCloudRunV2Service`, `GoogleCloudRunV2Job` and `GoogleCloudRunV2Execution`. The region list for `TestCloudRunAllLocations` is `run.projects.locations.list` from the Cloud Run Admin API v1 discovery document (v2 has no such method).

| Mapping | Documented method | Request |
|---|---|---|
| `services-europe-west2-page1.json`, `-page2.json` | `run.projects.locations.services.list` | `GET /v2/projects/e2e-project/locations/europe-west2/services?pageSize=1000`; page 1 returns `nextPageToken`, page 2 is matched on that exact `pageToken` (P2-14) |
| `services-us-central1.json` | same | `GET /v2/projects/e2e-project/locations/us-central1/services?pageSize=1000` |
| `jobs-europe-west2.json`, `jobs-us-central1.json` | `run.projects.locations.jobs.list` | `GET /v2/projects/e2e-project/locations/<region>/jobs?pageSize=1000` |
| `executions.json` | `run.projects.locations.jobs.executions.list` | `GET .../jobs/nightly-export/executions?pageSize=10` (`max_executions_per_job` default) |
| `services-wildcard-*.json` | services.list with parent `.../locations/-` | 400 `INVALID_ARGUMENT`: the spec says the services parent "cannot be the \"-\" wildcard" |
| `wild-*.json` | v1 `run.projects.locations.list`, and the v2 lists for project `e2e-wild` | one region, europe-west1, with one service; jobs under `-` answer an empty list (the spec neither allows nor forbids the wildcard for jobs) |
| `zz-catch-all.json` | none | anything else returns 599, so nothing passes through; it has a fixed id and the tests fail on any request it answered (P2-15, request journal on) |

`fixture/remove/` and `fixture/break/` hold higher-priority mappings the test posts to `/__admin/mappings` for the removal step and for `E2E_BREAK_FIXTURE=1` (break adds a stray us-central1 service).

`TestCloudRun` names its regions, so every list is a documented call. `TestCloudRunAllLocations` leaves `locations` empty, which the plugin documents as "every region is scanned"; it lists services under `locations/-`, which the spec refuses, so that test fails on the current plugin (audit item B4, phase2-fakes.md). Confirm the refusal on a real project before changing the plugin.

The test creates the GCS bucket assets `e2e-orders-data` and `e2e-exports` first, so the plugin's FEEDS edges from them are written and asserted.
