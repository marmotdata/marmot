# powerbi

The fake is the stack's HTTPS proxy (`fakes/proxy`), serving WireMock mappings for `login.microsoftonline.com` and
`api.powerbi.com`. The plugin has no setting for either address, so it reaches them through `HTTPS_PROXY`, and the
proxy answers with a certificate signed by the stack's test CA. The mappings were written from Microsoft's REST
reference, not recorded from a tenant.

| Endpoint | Fixture |
|---|---|
| `POST login.microsoftonline.com/<tenant>/oauth2/v2.0/token` | the client credentials grant, matched on `client_id`, `client_secret`, `grant_type` and the Power BI scope |
| `GET /v1.0/myorg/admin/workspaces/modified?excludeInActiveWorkspaces=true&excludePersonalWorkspaces=true` | one workspace |
| `POST /v1.0/myorg/admin/workspaces/getInfo?lineage=true&datasourceDetails=true&datasetSchema=true&datasetExpressions=true` | 202 with a scan id, for a body naming that workspace |
| `GET /v1.0/myorg/admin/workspaces/scanStatus/<id>` | `Running` once, then `Succeeded` (a WireMock scenario named per run) |
| `GET /v1.0/myorg/admin/workspaces/scanResult/<id>` | the Finance workspace: a semantic model with three tables read from SQL Server (through a shared expression), Snowflake and Databricks and an auto date table, a Power BI report and a paginated report, a dashboard, a dataflow, a datamart and a `Lakehouse` array |

`fixture/remove` returns the scan result without the dashboard. `fixture/break` renames the report and drops a
column from Orders.

Sources: the Power BI REST reference, read 2026-12-19: Admin - WorkspaceInfo GetModifiedWorkspaces,
PostWorkspaceInfo, GetScanStatus and GetScanResult (https://learn.microsoft.com/en-us/rest/api/power-bi/admin), and
the Microsoft identity platform client credentials flow
(https://learn.microsoft.com/en-us/entra/identity-platform/v2-oauth2-client-creds-grant-flow). The scan result
follows the GetScanResult sample, including its capitalised `UpstreamDataflows` on a datamart. The reference
documents no Fabric item arrays; the `Lakehouse` array follows the shape Fabric scans return (an `id`, a `name`, a
`description` and a `state`), which the plugin reads generically. Check these when updating the fake.

The refresh tools and the `refresh_failed` trigger are covered by the plugin's unit tests against a fake of the
same REST shapes. The suite has no way to call a plugin's tools through Marmot.
