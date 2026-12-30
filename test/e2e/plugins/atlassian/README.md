# atlassian

The fake is the stack's HTTPS proxy (`fakes/proxy`), serving WireMock mappings for `e2e-test.atlassian.net`. The test
sets `site_url: https://e2e-test.atlassian.net` with an email and API token. The plugin calls the site directly with
Basic auth through `HTTPS_PROXY`, and the proxy answers with a certificate signed by the stack's test CA. The OAuth
gateway path (`api.atlassian.com`, for connected pipelines) is not exercised.

| Endpoint | Fixture |
|---|---|
| `GET /rest/api/3/project/search?maxResults=100&expand=description,lead,url` with startAt 0, then 1 | ENG (with lead and category), then OPS (next-gen) |
| `GET /rest/api/3/search/jql` with the plugin's JQL per project and its `fields` list | ENG-1 (story, ADF description, labels) and ENG-2 (subtask); OPS has none |
| `GET /wiki/api/v2/spaces?limit=250&status=current&description-format=plain` | DOCS (global) and ~ada (personal, skipped) |
| `GET /wiki/api/v2/spaces/98301/pages?status=current&limit=50&body-format=atlas_doc_format`, two pages by `cursor` | homepage, a child page, a page only some may view that is left out, and a page inside a folder |
| `GET /wiki/api/v2/pages/<id>/restriction-state`, `GET /wiki/api/v2/folders/300` and its `restriction-state` | `OPEN`, and `VIEW_RESTRICTED` for the page that is left out |
| `GET /rest/api/3/project/ENG/permissionscheme` | one group may browse ENG, so its issues' texts are closed |
| `GET /wiki/api/v2/spaces/98301/permissions`, `GET /wiki/rest/api/group/by-id` | the site's group of every Confluence user may view DOCS, so its pages' texts are open |
| `POST /wiki/api/v2/users-bulk` | names for the owner and author account ids; an unknown id gets none |

`fixture/tools` is loaded only by the `Tools` subtest, which builds the plugin and drives it over the plugin protocol
with `fixture/toolcall` (the OSS server has no endpoint for tools), its process pointed at the same proxy and CA:

| Endpoint | Fixture |
|---|---|
| `GET /rest/api/3/issue/ENG-1` with the read fields, and `GET .../comment?orderBy=-created&maxResults=5` | ENG-1 and one comment |
| `GET /rest/api/3/search/jql` with `project in ("ENG") AND (labels = data) ORDER BY updated DESC` | ENG-1: the caller's JQL confined to the allowed project |
| `GET /rest/api/3/issue/ENG-1?fields=status,project,updated`, then `POST .../comment` | matches only a body ending with the task run line and carrying the `marmot.task_run` property |
| `GET /wiki/api/v2/spaces?keys=DOCS`, `GET /wiki/api/v2/pages` by space and title, `POST /wiki/api/v2/pages` | DOCS, no page with the title, and a draft that matches only `status: draft` in ADF with the task run line |

A write built without the task run reaches the catch-all, so `RequireAllMatched` fails. The stale and out-of-scope
calls must make no request, which the test checks against the proxy's journal.

`fixture/remove` drops the Guide page and its author from the lookup. `fixture/break` renames ENG-1 and drops ENG-2 (P2-27).

Sources: the Jira Cloud platform REST API v3 OpenAPI description,
https://developer.atlassian.com/cloud/jira/platform/swagger-v3.v3.json, for `project/search` and the enhanced JQL
`search/jql`. The Confluence Cloud REST API v2 OpenAPI description,
https://developer.atlassian.com/cloud/confluence/openapi-v2.v3.json, for spaces, pages, folders, `restriction-state` and users-bulk. The tools'
issue, comment, createmeta, transition, assignee, issue link and issue property shapes are from the same Jira
description, and Confluence search from the Confluence Cloud REST API v1 OpenAPI description,
https://developer.atlassian.com/cloud/confluence/swagger.v3.json (`/wiki/rest/api/search`). Check these when updating
the fake.
