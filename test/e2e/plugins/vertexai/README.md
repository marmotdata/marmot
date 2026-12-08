# vertexai fake

The vertexai plugin talks to the Vertex AI API v1 through `google.golang.org/api/aiplatform/v1` with `endpoint` set, so the test points it at WireMock (`wiremock/wiremock:3.13.2`, Apache-2.0) serving declarative mappings. There is no Vertex AI emulator.

Source of truth: the Vertex AI API v1 discovery document, `https://aiplatform.googleapis.com/$discovery/rest?version=v1`, revision `20261028`, as vendored in `google.golang.org/api@v0.311.0/aiplatform/v1/aiplatform-api.json` (the client the plugin is built with). Response bodies use only fields that document defines for `GoogleCloudAiplatformV1Model`, `Endpoint`, `Dataset`, `FeatureGroup`, `Feature` and `PipelineJob`. `Dataset.metadata` is untyped in the discovery document; the fixture uses the `inputConfig` keys the plugin reads (`datasets.go datasetSources`).

| Mapping | Documented method | Request |
|---|---|---|
| `fixture/mappings/models.json` | `aiplatform.projects.locations.models.list` | `GET /v1/projects/e2e-project/locations/europe-west4/models` |
| `fixture/mappings/endpoints.json` | `aiplatform.projects.locations.endpoints.list` | `GET /v1/projects/e2e-project/locations/europe-west4/endpoints` |
| `fixture/mappings/datasets.json` | `aiplatform.projects.locations.datasets.list` | `GET /v1/projects/e2e-project/locations/europe-west4/datasets` |
| `fixture/mappings/featuregroups.json` | `aiplatform.projects.locations.featureGroups.list` | `GET /v1/projects/e2e-project/locations/europe-west4/featureGroups` |
| `fixture/mappings/features.json` | `aiplatform.projects.locations.featureGroups.features.list` | `GET /v1/projects/e2e-project/locations/europe-west4/featureGroups/customer_features/features` |
| `fixture/mappings/pipelinejobs.json` | `aiplatform.projects.locations.pipelineJobs.list` | `GET /v1/projects/e2e-project/locations/europe-west4/pipelineJobs` |
| `fixture/mappings/zz-catch-all.json` | none | anything else returns 599, so nothing passes through |

`fixture/remove/` and `fixture/break/` hold higher-priority mappings the test posts to `/__admin/mappings` for the removal step and for `E2E_BREAK_FIXTURE=1`.
