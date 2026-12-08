# vertexai fake

The vertexai plugin talks to the Vertex AI API v1 through `google.golang.org/api/aiplatform/v1` with `endpoint` set, so the test points it at WireMock (`wiremock/wiremock:3.13.2`, Apache-2.0) serving declarative mappings. There is no Vertex AI emulator.

Source of truth: the Vertex AI API v1 discovery document, `https://aiplatform.googleapis.com/$discovery/rest?version=v1`, revision `20261114` (https://github.com/googleapis/google-api-go-client/blob/main/aiplatform/v1/aiplatform-api.json, read 2026-12-08). Response bodies use only fields that document defines for `GoogleCloudAiplatformV1Model`, `Endpoint`, `Dataset`, `FeatureGroup`, `Feature` and `PipelineJob`. `Dataset.metadata` is untyped in the discovery document; the tabular dataset uses the shape Google's own SDK writes, `inputConfig.bigquerySource.uri` (https://github.com/googleapis/python-aiplatform/blob/main/google/cloud/aiplatform/datasets/_datasources.py, main, lines 88-91), never keys taken from the plugin. Feature-group features carry no `valueType` ("Only applicable for Vertex AI Feature Store (Legacy)") but do carry `versionColumnName`.

Every list matches `pageSize=100` (pipeline jobs: `pageSize=50`, the `max_pipeline_jobs` default, and `orderBy=create_time desc`). Models come over two pages: page 1 returns `nextPageToken`, page 2 is matched on that exact `pageToken` (P2-14). The catch-all has a fixed id and the tests fail on any request it answered (P2-15, request journal on).

| Mapping | Documented method | Request |
|---|---|---|
| `fixture/mappings/models-page1.json`, `models-page2.json` | `aiplatform.projects.locations.models.list` | `GET /v1/projects/e2e-project/locations/europe-west4/models` |
| `fixture/mappings/endpoints.json` | `aiplatform.projects.locations.endpoints.list` | `GET /v1/projects/e2e-project/locations/europe-west4/endpoints` |
| `fixture/mappings/datasets.json` | `aiplatform.projects.locations.datasets.list` | `GET /v1/projects/e2e-project/locations/europe-west4/datasets` (none) |
| `fixture/mappings/uc1-*.json` | the lists for `us-central1` | one tabular dataset (`TestVertexAITabularDataset`); models, endpoints and feature groups empty |
| `fixture/mappings/featuregroups.json` | `aiplatform.projects.locations.featureGroups.list` | `GET /v1/projects/e2e-project/locations/europe-west4/featureGroups` |
| `fixture/mappings/features.json` | `aiplatform.projects.locations.featureGroups.features.list` | `GET /v1/projects/e2e-project/locations/europe-west4/featureGroups/customer_features/features` |
| `fixture/mappings/pipelinejobs.json` | `aiplatform.projects.locations.pipelineJobs.list` | `GET /v1/projects/e2e-project/locations/europe-west4/pipelineJobs` |
| `fixture/mappings/zz-catch-all.json` | none | anything else returns 599, so nothing passes through |

`fixture/remove/` and `fixture/break/` hold higher-priority mappings the test posts to `/__admin/mappings` for the removal step and for `E2E_BREAK_FIXTURE=1`.

`TestVertexAITabularDataset` expects the documented source URI and FEEDS edge for the tabular dataset; the plugin reads `inputConfig.uri|gcs_uri|bigquery_uri`, not `bigquerySource.uri`, so it fails on the current plugin (audit item B1). Feature-group columns have an empty type because the spec gives none (audit item B2: the plugin reads the legacy-only `valueType`). The tests create the bucket and BigQuery table assets the plugin's FEEDS edges come from, so those edges are written and asserted.
