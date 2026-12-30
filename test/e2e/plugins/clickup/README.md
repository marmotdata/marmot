# clickup

The fake is the stack's HTTPS proxy (`fakes/proxy`), serving WireMock mappings for `https://api.clickup.com/api/v2`.
The plugin has no endpoint setting, so it reaches the fake through `HTTPS_PROXY`. Every mapping matches the bare
`Authorization: pk_e2e_clickup_token` header (a personal token goes without `Bearer`), `Content-Type: application/json`,
the path and, for listings, `archived=false`.

| Request | Fixture |
|---|---|
| `GET /team` | workspace 9001 Acme Analytics, with two members whose email addresses the plugin must drop |
| `GET /team/9001/space` | Data Platform (public, three statuses, ClickApps, a member) and Finance (two statuses) |
| `GET /space/{id}/folder` | Pipelines; Dashboards (hidden, its own statuses); Ingestion jobs, nested in Pipelines; none in Finance |
| `GET /space/{id}/list`, `GET /folder/{id}/list` | folderless Datasets and Budgets; Incidents (priority, due date, two-line description) in Pipelines; Executive dashboards in Dashboards; Nightly loads (its own statuses) in Ingestion jobs |
| `GET /list/{id}/field` | Incidents: drop-down, email, text, people and a relationship field linking Datasets; Datasets: labels and a relationship field linking list 9999, which nothing catalogues |
| `GET /api/v3/workspaces/9001/{folder,list}/{id}/acls` | who may see each folder and the two lists with a description; none is private |
| `GET /task/abc123`, `GET /list/4001`, `PUT /task/abc123` (`fixture/tools`) | task abc123 in Incidents with status to do; the PUT's body must be `{"status": "in progress"}` |
| `GET /list/4001/task` (`fixture/preview`) | two tasks of Incidents, loaded only for the preview call |

`fixture/mappings` maps no task endpoint, so a discovery that read tasks would hit the proxy's catch-all and fail
`RequireAllMatched`. The members are `Ada Lovelace` and `E2E-TRAP-MEMBER` with `e2e-trap@private.example`; members are
off by default, so none of them may reach an asset. The preview tasks carry the same address as creator, assignee and an
email field value, `E2E-TRAP-BODY` as their description and `E2E-TRAP-TEXT` in a text field; the second task is named
`E2E-TRAP-TASK reported by Jane Roe`. The test fails if any of them reaches an asset, and if the preview shows the
email, member or description.

`fixture/remove` empties the folderless lists of Finance, removing Budgets. `fixture/limit` makes Finance and Pipelines private. `fixture/break` changes the description of
Incidents.

Sources (read 2026-12-21): ClickUp's published OpenAPI reference, https://developer.clickup.com/openapi/clickup-api-v2-reference.json
(OpenAPI 3.1, "ClickUp API v2 Reference"), for every path, query parameter and response shape (`GetAuthorizedTeams`,
`GetSpaces`, `GetFolders` with `parent_folder`, `GetFolderlessLists`, `GetLists`, `GetAccessibleCustomFields`, `GetList`,
`GetTasks`, `GetTask`, `UpdateTask`, `CreateTask`, `DeleteTask`, `CreateTaskComment`); rate limits
https://developer.clickup.com/docs/rate-limits and authentication https://developer.clickup.com/docs/authentication.
The reference leaves a relationship field's `type_config` undocumented; the fixture uses the `list_relationship` type
with `subcategory_id` naming the linked list, as ClickUp's API returns it. Check these when updating the fake.
Who may see a folder or list (read 2026-12-30): https://developer.clickup.com/reference/publicgetacl.
