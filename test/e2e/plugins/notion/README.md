# notion

The fake is the stack's HTTPS proxy (`fakes/proxy`), serving WireMock mappings for `api.notion.com`. The plugin
hard-codes `https://api.notion.com`, so it reaches the fake through `HTTPS_PROXY`.

Every mapping matches `Authorization: Bearer secret_e2e` and `Notion-Version: 2026-12-01`.

| Endpoint | Fixture |
|---|---|
| `GET /v1/users/me` | a bot owned by the workspace, as an internal integration is; `fixture/personal` makes a person own it, whose texts the run stores closed |
| `POST /v1/search` filtered to `data_source` | one data source, Customers, inside the page Team Home |
| `POST /v1/search` filtered to `page`, two pages by `start_cursor` | a workspace page, a child page, a database row (skipped), a page inside a column (block parent) and a page in the trash |
| `GET /v1/users?page_size=100` | a person with a name, a person with a null name (shown by email) and a bot |
| `GET /v1/blocks/{id}` | two column blocks leading back to Team Home |
| `GET /v1/pages/{id}/markdown` | content for each kept page |

`fixture/remove` returns search page 2 without the column page. `fixture/break` renames Onboarding and drops the second page of search page 1 (P2-27).

The response shapes follow the Notion API reference for the version the plugin sends. Check these pages when updating the fake:

- https://developers.notion.com/reference/get-self
- https://developers.notion.com/reference/post-search
- https://developers.notion.com/reference/get-users
- https://developers.notion.com/reference/retrieve-a-block
- https://developers.notion.com/reference/property-object: a title property's schema is `"title": {}`, which the
  fixture returns as the real API does

- https://developers.notion.com/reference/page and https://developers.notion.com/reference/data-source (API version
  2026-12-01, the latest): objects carry `in_trash` only; `archived` was removed from responses in 2026-03-11, so the
  fake does not send it (audit A1, 2026-12-08)

Notion publishes no OpenAPI description. The plugin decodes the title schema `{}` correctly (workspace.go), so the
test is not an expected failure.
