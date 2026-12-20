# dataform

The fake is the stack's HTTPS proxy (`fakes/proxy`), serving WireMock mappings for `oauth2.googleapis.com`,
`dataform.googleapis.com` and `datalineage.googleapis.com`. The plugin has no endpoint setting, so it reaches the fake
through `HTTPS_PROXY`. Every Dataform and Data Lineage mapping requires the bearer token the token mapping issues.

| Endpoint | Fixture |
|---|---|
| `POST /token` | the access token for the throwaway service account key the test makes |
| `GET .../locations/us-central1/repositories` | one repository, `analytics`, linked to a Git remote |
| `GET .../repositories/analytics/releaseConfigs` | `production`, released as compilation result `prod-1` |
| `GET .../repositories/analytics/workflowConfigs` | `nightly`, running the `daily` tag with its dependencies |
| `GET .../compilationResults/prod-1:query` | a declared source, a table, a view, an incremental table and an assertion on the view |
| `POST .../locations/us:searchLinks` | links into `stg_orders` and out of `orders_v` (one to a Cloud Storage file); every other search finds none |
| `POST .../locations/us:batchSearchLinkProcesses` | a process for each BigQuery link |
| `GET .../locations/us/processes/<id>` | the two processes |

`fixture/remove` drops `fct_orders` from the compilation. `fixture/break` compiles `orders_v` as a table, which moves
its MRN.

Source: Google's published discovery documents, `https://dataform.googleapis.com/$discovery/rest?version=v1`
(revision 20261213: `Repository`, `ReleaseConfig`, `WorkflowConfig`, `CompilationResultAction`, `Relation`,
`Assertion`, `Declaration`, `Target`) and `https://datalineage.googleapis.com/$discovery/rest?version=v1` (revision
20261215: `SearchLinksRequest`, `Link`, `BatchSearchLinkProcessesResponse`, `Process`). The Google error envelope and
the list `pageSize`/`pageToken` convention are Google's standard REST forms. Check these when updating the fake.
