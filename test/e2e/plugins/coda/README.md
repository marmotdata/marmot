# coda

The fake is the stack's HTTPS proxy (`fakes/proxy`), serving WireMock mappings for `https://coda.io/apis/v1`. The plugin
has no endpoint setting, so it reaches the fake through `HTTPS_PROXY`. Every API mapping matches
`Authorization: Bearer e2e-coda-token`, the path and, for listings, `limit=100`.

| Request | Fixture |
|---|---|
| `GET /docs` | Team handbook (folder Operations) and Sales tracker (folder Sales), both in workspace Acme Analytics, and `E2E-TRAP-LIMITED layoffs` in a folder of its own, owned by Grace Hopper with the owner email `e2e-trap-owner@private.example` |
| `GET /docs/{id}/acl/permissions` | Team handbook is shared with its workspace, Sales tracker with its owner's email domain, the third doc with one person and one group, so it must be left out |
| `GET /docs/{id}/pages` | Welcome (subtitle), Onboarding (hidden, under Welcome) and Status page (an embed); Pipeline in Sales tracker; every page names `E2E-TRAP-AUTHOR` with an email as author and editor |
| `POST /docs/{id}/pages/{id}/export`, `GET .../export/{id}`, `GET /blobs/DOC_EXPORT_RENDERING/{id}` | Markdown of the three canvas pages; Welcome's export answers `inProgress` on its first poll of a run (a WireMock scenario that returns to its start once complete), and its text holds a mailto link and an email address |
| `GET /docs/{id}/tables`, `GET /docs/{id}/tables/{id}` | Teams and Projects and the view Active teams (of Teams, filtered) in Team handbook; Deals in Sales tracker |
| `GET /docs/{id}/tables/{id}/columns` | Teams: text and person; Projects: text, select, a lookup of Teams, email, a calculated number with `E2E-TRAP-FORMULA` in its formula, currency; Deals: text, a lookup of a table in a doc nothing catalogues, number; every column has `E2E-TRAP-DEFAULT` as its default value formula |
| `GET /docs/E2eDocA1`, `GET .../rows/i-E2eRow1`, `PUT .../rows/i-E2eRow1`, `POST .../rows`, `GET /mutationStatus/{id}` (`fixture/tools`) | the doc, whose sharing is checked before a tool, and row Migration of Projects with status Planned; the PUT's body must set only Status to Active and the POST's must add Name Launch and Status Planned; the update's status answers `completed: false` first |
| `GET .../rows?limit=10&valueFormat=simple` (`fixture/preview`) | two rows of Projects, loaded only for the preview call |

`fixture/mappings` maps no row endpoint, so a discovery that read rows would hit the proxy's catch-all and fail
`RequireAllMatched`. The rows carry `e2e-trap-row@private.example` in the email column and the second is named
`E2E-TRAP-ROWNAME launch`. The test fails if any trap reaches an asset or the stored page text, and if the preview shows
the email column.

`fixture/remove` drops Status page from Team handbook's pages. `fixture/limit` shares Sales tracker with a
person and a group alone. `fixture/break` renames Team handbook.

Sources (read 2026-12-21): Coda's published OpenAPI description, https://coda.io/apis/v1/openapi.json (OpenAPI 3.0,
version 1.7.0, now titled "Superhuman Docs API"), for every path, query parameter and response shape (`listDocs`, `getDoc`, `getPermissions`,
`listPages`, `beginPageContentExport`, `getPageContentExportStatus`, `listTables`, `getTable`, `listColumns`, `getRow`,
`updateRow`, `upsertRows`, `listRows`, `getMutationStatus`) and for the `Doc`, `Page`, `Table`, `Column`,
`ColumnFormat`, `PersonValue` and error schemas. The description gives the download link of an export as a blob URL on
the API host; the fixture serves it on `coda.io`. Check these when updating the fake.
