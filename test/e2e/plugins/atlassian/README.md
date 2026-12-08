# atlassian

The fake is the stack's HTTPS proxy (`fakes/proxy`), serving WireMock mappings for `e2e-test.atlassian.net`. The test
sets `site_url: https://e2e-test.atlassian.net` with an email and API token. The plugin calls the site directly with
Basic auth through `HTTPS_PROXY`, and the proxy answers with a certificate signed by the stack's test CA. The OAuth
gateway path (`api.atlassian.com`, for connected pipelines) is not exercised.

| Endpoint | Fixture |
|---|---|
| `GET /rest/api/3/project/search?maxResults=100&expand=description,lead,url` with startAt 0, then 1 | ENG (with lead and category), then OPS (private, next-gen) |
| `GET /rest/api/3/search/jql` with the plugin's JQL per project and its `fields` list | ENG-1 (story, ADF description, labels) and ENG-2 (subtask); OPS has none |
| `GET /wiki/api/v2/spaces?limit=250&status=current&description-format=plain` | DOCS (global) and ~ada (personal, skipped) |
| `GET /wiki/api/v2/spaces/98301/pages?status=current&limit=50&body-format=atlas_doc_format`, two pages by `cursor` | homepage, a child page, and a page inside a folder |
| `POST /wiki/api/v2/users-bulk` | names for the owner and author account ids; an unknown id gets none |

`fixture/remove` drops the Guide page and its author from the lookup. `fixture/break` renames ENG-1 and drops ENG-2 (P2-27).

Sources: the Jira Cloud platform REST API v3 OpenAPI description,
https://developer.atlassian.com/cloud/jira/platform/swagger-v3.v3.json, for `project/search` and the enhanced JQL
`search/jql`. The Confluence Cloud REST API v2 OpenAPI description,
https://developer.atlassian.com/cloud/confluence/openapi-v2.v3.json, for spaces, pages and users-bulk. Check these
when updating the fake.
