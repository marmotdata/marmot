# fabric

The fake is the stack's HTTPS proxy (`fakes/proxy`), serving WireMock mappings for `login.microsoftonline.com` and
`api.fabric.microsoft.com`. The plugin has no setting for either address, so it reaches them through `HTTPS_PROXY`,
and the proxy answers with a certificate signed by the stack's test CA. The mappings were written from Microsoft's
published Fabric REST API specifications, not recorded from a tenant.

| Endpoint | Fixture |
|---|---|
| `POST login.microsoftonline.com/<tenant>/oauth2/v2.0/token` | the client credentials grant, matched on `client_id`, `client_secret`, `grant_type` and the Fabric scope |
| `GET /v1/workspaces` | one workspace and a continuation token, then an empty last page |
| `GET /v1/workspaces/<id>/items` | one item of each type the plugin catalogues and a semantic model it leaves out |
| `GET /v1/workspaces/<id>/{lakehouses,warehouses,mirroredDatabases,eventhouses,kqlDatabases}` | the typed listings with their properties |
| `GET /v1/workspaces/<id>/lakehouses/<id>/tables` | two tables, one of them a shortcut |
| `GET /v1/workspaces/<id>/items/<id>/shortcuts` | an ADLS Gen2 table shortcut, an S3 files shortcut and a OneLake shortcut to the warehouse |
| `POST /v1/workspaces/<id>/mirroredDatabases/<id>/getTablesMirroringStatus` | one mirrored table |
| `POST /v1/workspaces/<id>/items/<id>/getDefinition` | the mirror's `mirroring.json` (an Azure SQL source) at once; the pipeline's `pipeline-content.json` through a long running operation |
| `GET /v1/connections/<id>` | the SQL connection the mirror uses |
| `GET /v1/operations/<id>`, `GET /v1/operations/<id>/result` | the finished operation and its definition |

`fixture/remove` lists the items without the eventstream. `fixture/break` renames the notebook and drops the
`orders` table.

Sources: microsoft/fabric-rest-api-specs at commit 178f5df1e332c10356ca37d5a2262dc2090f8691 (platform, lakehouse,
warehouse, mirroredDatabase, eventhouse, kqlDatabase and dataPipeline specs and their examples), read 2026-12-20,
and the Microsoft identity platform client credentials flow
(https://learn.microsoft.com/en-us/entra/identity-platform/v2-oauth2-client-creds-grant-flow). The specs describe a
definition's parts but not the content of `mirroring.json` or `pipeline-content.json`; those follow the item
definition articles on Microsoft Learn. Check these when updating the fake.

The job tools and the `job_failed` trigger are covered by the plugin's unit tests against a fake of the same REST
shapes. The suite has no way to call a plugin's tools through Marmot.
