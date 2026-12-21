# datahub fake

The datahub plugin reads DataHub's GraphQL API at the `url` it is given, so the test points it at WireMock (`wiremock/wiremock:3.13.3`, Apache-2.0) serving declarative mappings. A real DataHub quickstart needs several gigabytes and half a dozen containers, so it is not used.

Source of truth: DataHub's published GraphQL schema, `datahub-graphql-core/src/main/resources/*.graphql` and `interfaces/*.graphql` at tag `v1.10.0` (https://github.com/datahub-project/datahub/tree/v1.10.0/datahub-graphql-core/src/main/resources, read 2026-12-20). Every operation the plugin sends was validated against that schema with `github.com/vektah/gqlparser/v2`, and the response bodies use only fields the schema defines for `ScrollResults`, `Dataset`, `Container`, `Dashboard`, `Chart`, `DataFlow`, `DataJob`, `MLModel`, `GlossaryNode` and `GlossaryTerm`. URN shapes follow DataHub's key aspects: `urn:li:dataset:(urn:li:dataPlatform:<platform>,<name>,<ENV>)`, `urn:li:dashboard:(<tool>,<id>)`, `urn:li:chart:(<tool>,<id>)`, `urn:li:dataFlow:(<orchestrator>,<flow>,<cluster>)` and `urn:li:dataJob:(<flow urn>,<job>)`; Looker ids follow DataHub's Looker source (`dashboards.<id>`, `dashboard_elements.<id>`, `looks.<id>`, `<project>.view.<view>`).

The bodies are the same as the plugin's unit-test responses in `plugins/datahub/datahub/testdata`. Requests are matched on `operationName`, the entity type in `variables.input.types`, the `*` query, the bearer token and, for operations that carry lineage, `withLineage: true`.

| Mapping | Operation | What it returns |
|---|---|---|
| `fixture/mappings/marmotGlossaryNodes.json`, `marmotGlossaryTerms.json` | `scrollAcrossEntities` over `GLOSSARY_NODE` and `GLOSSARY_TERM` | the Sales group and its Customer and Order terms; Customer names Order and a retired term DataHub does not list as related terms, through `relationships` of type `IsA`, `HasA` and `IsRelatedTo` (the `GlossaryRelatedTerms` aspect) |
| `fixture/mappings/marmotContainers.json` | over `CONTAINER` | a Snowflake database and schema |
| `fixture/mappings/marmotDatasets.json`, `marmotDatasets-page2.json` | over `DATASET`, two pages | Snowflake tables and a view with column lineage, a dbt model and a dbt source linked to its Snowflake sibling, an S3 path, a Kafka topic under a platform instance, a Looker view and a Teradata table; page 2 is matched on the exact `scrollId` page 1 returns |
| `fixture/mappings/marmotDashboards.json`, `marmotCharts.json` | over `DASHBOARD` and `CHART` | a Looker dashboard with one tile, and a look |
| `fixture/mappings/marmotDataFlows.json`, `marmotDataJobs.json` | over `DATA_FLOW` and `DATA_JOB` | an Airflow DAG and task reading the S3 path and a Snowflake table, writing the orders table, with column lineage |
| `fixture/mappings/marmotMLModels.json` | over `MLMODEL` | an MLflow model trained on orders |
| `fixture/mappings/zz-catch-all.json` | none | anything else returns 599, so nothing passes through |

`fixture/remove/` and `fixture/break/` hold higher-priority mappings the test posts to `/__admin/mappings` for the removal step and for `E2E_BREAK_FIXTURE=1`. The catch-all has a fixed id and the test fails on any request it answered.
