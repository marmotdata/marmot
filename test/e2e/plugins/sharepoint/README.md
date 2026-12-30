# sharepoint

The fake is the stack's HTTPS proxy (`fakes/proxy`), serving WireMock mappings for `login.microsoftonline.com` and
`graph.microsoft.com`. The plugin has no setting for either address, so it reaches them through `HTTPS_PROXY`, and the
proxy answers with a certificate signed by the stack's test CA. The mappings were written from Microsoft's
published Graph description and reference, not recorded from a tenant.

| Endpoint | Fixture |
|---|---|
| `POST login.microsoftonline.com/<tenant>/oauth2/v2.0/token` | the client credentials grant, matched on `client_id`, `client_secret`, `grant_type` and the Graph scope |
| `GET /v1.0/sites/contoso.sharepoint.com:/sites/Finance` | the Finance site, by its URL |
| `GET /v1.0/sites/<id>/drives` | one document library owned by the Finance group |
| `GET /v1.0/groups/<id>/owners` | two owners, one without a display name |
| `GET /v1.0/drives/<id>/items/root/children?$top=200` | a folder and README.md, then a second page through `@odata.nextLink` holding a deleted item |
| `GET /v1.0/drives/<id>/items/<folder>/children?$top=200` | a Word document |
| `GET /v1.0/sites/<id>/lists` and `.../lists/<id>/columns` | a custom list with five visible columns and a hidden one, a document library list and a hidden list |
| `GET /v1.0/sites/<id>/pages/microsoft.graph.sitePage` and `.../pages/<id>/microsoft.graph.sitePage?$expand=canvasLayout` | one page with two text web parts and an image web part |
| `GET /v1.0/sites/<id>/lists?$select=id,webUrl,system` and `.../lists/<id>/drive` | the page library |
| `GET /v1.0/drives/<id>/root/delta` with `Prefer: hierarchicalsharing` | the items of each Finance library, with a `shared` facet on the root and on the Layoffs folder, benefits.md in it and the Pay bands page |
| `GET .../permissions` of each library, the list and those three items | owners, members and visitors, except Layoffs (owners) and Pay bands (owners and members) |
| `GET /v1.0/teams/<id>`, `.../channels`, `/groups/<id>/owners`, `/groups/<id>/sites/root` | the Data Platform team, a standard channel, a private one that is left out, its owner and its site with an empty library |

`fixture/remove` lists the Finance library root without README.md. `fixture/limit` closes the Reports folder to visitors. `fixture/break` renames the Rows column.

Sources, read 2026-12-20, and 2026-12-30 for permissions: the Microsoft Graph v1.0 OpenAPI description
(https://github.com/microsoftgraph/msgraph-metadata, `openapi/v1.0/openapi.yaml`) for the paths and the `site`,
`drive`, `driveItem`, `list`, `columnDefinition`, `sitePage`, `canvasLayout`, `textWebPart`, `team`, `channel` and
`directoryObject` shapes; the Graph reference pages for these operations (https://learn.microsoft.com/graph/api/overview)
for their sample responses and paging; and the Microsoft identity platform client credentials flow
(https://learn.microsoft.com/en-us/entra/identity-platform/v2-oauth2-client-creds-grant-flow).

The tools and the `new_file` and `channel_keyword` triggers are covered by the plugin's unit tests against a fake of
the same shapes. The suite has no way to call a plugin's tools through Marmot.
