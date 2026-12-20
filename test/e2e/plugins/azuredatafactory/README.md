# azuredatafactory

The fake is the stack's HTTPS proxy (`fakes/proxy`), serving WireMock mappings for `login.microsoftonline.com` and
`management.azure.com`. The plugin has no setting for either address, so it reaches them through `HTTPS_PROXY`, and
the proxy answers with a certificate signed by the stack's test CA. The mappings were written from Microsoft's
published REST API specification, not recorded from a subscription.

| Endpoint | Fixture |
|---|---|
| `POST login.microsoftonline.com/<tenant>/oauth2/v2.0/token` | the client credentials grant, matched on `client_id`, `client_secret`, `grant_type` and the Azure Resource Manager scope |
| `GET /subscriptions/<sub>/resourceGroups/rg-e2e-data/providers/Microsoft.DataFactory/factories` | one factory with GitHub integration |
| `GET <factory>/linkedservices` | Azure SQL Database, Blob Storage, Snowflake, Azure PostgreSQL, Databricks Delta Lake and a REST service, with secure strings and a Key Vault reference the plugin must not record |
| `GET <factory>/datasets` | a table on each database, a delimited text file, a parameterised Parquet dataset and a REST resource |
| `GET <factory>/dataflows` | a mapping data flow from PostgreSQL to Databricks |
| `GET <factory>/pipelines` | a pipeline with Copy, ForEach, Lookup, Execute Data Flow and Execute Pipeline activities, and the pipeline it runs |
| `GET <factory>/triggers` | a started schedule trigger |

Every Resource Manager mapping requires `api-version=2018-06-01` and the bearer token. `fixture/remove` returns the
trigger list without `tr_daily`. `fixture/break` changes a pipeline's description and drops a column from a dataset.

Sources: the Microsoft.DataFactory 2018-06-01 specification in `Azure/azure-rest-api-specs`
(`specification/datafactory/resource-manager/Microsoft.DataFactory/DataFactory/stable/2018-06-01/openapi.json`)
and its examples `Factories_ListByResourceGroup`, `Pipelines_ListByFactory`, `Datasets_ListByFactory`,
`LinkedServices_ListByFactory`, `DataFlows_ListByFactory` and `Triggers_ListByFactory`, read 2026-12-20, and the
Microsoft identity platform client credentials flow. Check these when updating the fake.

The run, cancel and trigger tools and the `pipeline_run_failed` trigger are covered by the plugin's unit tests
against a fake of the same REST shapes. The suite has no way to call a plugin's tools through Marmot.
