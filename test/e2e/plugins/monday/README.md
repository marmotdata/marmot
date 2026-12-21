# monday

The fake is the stack's HTTPS proxy (`fakes/proxy`), serving WireMock mappings for `https://api.monday.com/v2`.
The plugin has no endpoint setting, so it reaches the fake through `HTTPS_PROXY`. Every request is a GraphQL `POST /v2`,
and each mapping matches the bare `Authorization: e2e-monday-token` header, `API-Version: 2026-10`, the operation
name at the start of `$.query` and the exact `$.variables`.

| Operation | Fixture |
|---|---|
| `MarmotWorkspaces` `{page: 1}` | Data Platform (open, with a description) and Marketing (closed) |
| `MarmotBoards` `{page: 1}` | Pipeline incidents (folder, two owners, groups out of position order and one archived, a status column with a deactivated label, people, email, text, a connect boards column to Datasets, a mirror of Datasets' Tier and an archived column); Datasets (private, a dropdown and a connect boards column back to Pipeline incidents); Campaign calendar (share, a dropdown with 52 labels and a connect boards column to board 9999, which nothing catalogues); a subitems board and a document, which the plugin skips |
| `MarmotPreviewColumns`, `MarmotPreviewItems` (`fixture/preview`) | two items of Pipeline incidents, loaded only for the preview call |
| `MarmotToolItem`, `MarmotToolStatus`, `mutation MarmotChangeStatus` (`fixture/tools`) | item 5001 with status Working on it; the mutation's variables must set it to Done |

`fixture/mappings` maps no items query, so a discovery that read items would hit the proxy's catch-all and fail
`RequireAllMatched`. The second preview item is named `E2E-TRAP-ITEM reported by Jane Roe`, its text column holds
`E2E-TRAP-TEXT` and a phone number, and the answer carries an email column value `e2e-trap@private.example` that the
plugin never asked for; the test fails if any of them reaches an asset, and if the preview shows the email.

`fixture/remove` drops Campaign calendar from the board list. `fixture/break` changes the description of Pipeline
incidents.

Sources (read 2026-12-21): monday.com's published GraphQL schema, https://api.monday.com/v2/get_schema?format=sdl&version=2026-10,
for every query, mutation, argument and field name (`workspaces`, `boards` with `limit`, `page`, `state`, `order_by` and
`workspace_ids`, `Board.folder`, `owners`, `groups`, `columns` with `settings`, `items_page`, `column_values`, `StatusValue.label`,
`create_item`, `archive_item`, `change_simple_column_value`, `create_update`, `activity_logs`); and the API reference for
what the schema leaves as JSON: column settings for status https://developer.monday.com/api-reference/reference/status,
dropdown https://developer.monday.com/api-reference/reference/dropdown, connect boards
https://developer.monday.com/api-reference/reference/connect and mirror https://developer.monday.com/api-reference/reference/mirror,
errors https://developer.monday.com/api-reference/docs/errors and rate limits https://developer.monday.com/api-reference/docs/rate-limits.
Check these when updating the fake.
