# entraid

The fake is the stack's HTTPS proxy (`fakes/proxy`), serving WireMock mappings for `login.microsoftonline.us` and
`graph.microsoft.us`, the US Government cloud that the plugin's `authority_host` and `graph_host` settings select. Microsoft's
SDKs call those fixed hosts over https, so the plugin reaches them through `HTTPS_PROXY` and the proxy answers with a
certificate signed by the stack's test CA. Using the national cloud's hosts keeps these mappings apart from the other
Microsoft fakes that share the proxy on `login.microsoftonline.com` and `graph.microsoft.com`. The mappings were written
from Microsoft's published descriptions, not recorded from a tenant.

| Endpoint | Fixture |
|---|---|
| `GET login.microsoftonline.us/common/discovery/instance` and `.../<tenant>/v2.0/.well-known/openid-configuration` | the instance and tenant discovery azidentity's MSAL reads before signing in |
| `POST login.microsoftonline.us/<tenant>/oauth2/v2.0/token` | the client credentials grant, matched on `client_id`, `client_secret`, `grant_type` and the Graph scope |
| `GET /v1.0/groups` | two pages through `@odata.nextLink`: Engineering, Data Platform and Tenant Admins (dynamic), then Data Team (Microsoft 365), AD Finance (synced from Active Directory) and All staff (a distribution list the plugin leaves out) |
| `GET /v1.0/groups/<id>/members/graph.group` | Engineering in Data Platform; matched on `ConsistencyLevel: eventual` and `$count=true` |
| `GET /v1.0/groups/<id>/members/graph.user` | the people in each group, with phone numbers, job title, employee ID, office, department and manager the plugin must not copy |
| `GET /v1.0/servicePrincipals` | Snowflake (with a client secret, a certificate key and a signing thumbprint the plugin must not copy), Expense tool, Microsoft Graph (not an enterprise application) and a managed identity |
| `GET /v1.0/servicePrincipals/<id>/appRoleAssignedTo` | Snowflake: Engineering, AD Finance, a user and the distribution list; Expense tool: Data Platform |
| `GET /v1.0/directory/administrativeUnits` and `.../<id>/members/graph.group` | EMEA, holding Engineering |

`fixture/remove` lists the service principals without Expense tool. `fixture/break` renames Engineering and drops Data
Platform from the first page of groups.

Sources, read 2026-12-20: the Microsoft Graph v1.0 OpenAPI description
(https://github.com/microsoftgraph/msgraph-metadata, `openapi/v1.0/openapi.yaml`) for the paths and the `group`, `user`,
`servicePrincipal`, `passwordCredential`, `keyCredential`, `appRoleAssignment`, `administrativeUnit` and collection
shapes; the Graph reference pages for these operations (https://learn.microsoft.com/graph/api/overview) for their sample
responses, OData casts with `ConsistencyLevel: eventual` and paging; the Microsoft identity platform client credentials
flow (https://learn.microsoft.com/en-us/entra/identity-platform/v2-oauth2-client-creds-grant-flow) and OpenID Connect
discovery document; and the national cloud endpoints (https://learn.microsoft.com/graph/deployments).

The tools and the `group_member_added` trigger are covered by the plugin's unit tests against a fake of the same shapes.
The suite has no way to call a plugin's tools through Marmot.
