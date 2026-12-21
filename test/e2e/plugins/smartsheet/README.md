# smartsheet

The fake is the stack's HTTPS proxy (`fakes/proxy`), serving WireMock mappings for `https://api.smartsheet.com/2.0`.
The plugin has no endpoint setting, so it reaches the fake through `HTTPS_PROXY`. Every mapping matches the
`Authorization: Bearer e2e-smartsheet-token` header, the path and the query parameters the plugin sends.

| Request | Fixture |
|---|---|
| `GET /workspaces` | two pages joined by `lastKey`: Operations (owner), then Finance (admin) |
| `GET /workspaces/{id}/children`, `GET /folders/{id}/children` | Operations holds the Projects folder, Project tracker, the Weekly status report and the Ops dashboard; Projects holds Budget lines; Finance holds Invoices |
| `GET /sheets/{id}/columns` | Project tracker: primary, drop-down, contact, date, checkbox, formula, created-by and hidden multi-contact columns; Budget lines: a locked and a multi-select column; Invoices: an auto-number system column |
| `GET /sheets/{id}/crosssheetreferences` | Budget lines reads Project tracker; the others read nothing |
| `GET /reports/{id}/scope` | Weekly status reads Project tracker, Budget lines and the Finance workspace |
| `GET /sights/{id}` | Ops dashboard: a chart on Project tracker, a metric on Budget lines, a shortcut to Weekly status and a rich-text widget |
| `GET /sheets/{id}/rows/{rowId}`, `PUT /sheets/{id}/rows` (`fixture/tools`) | row 1 of Project tracker at sheet version 57; the PUT's body must set the Status cell to `Done` |
| `GET /sheets/{id}` (`fixture/preview`) | two rows of Project tracker, loaded only for the preview call, asked for without the contact columns |

`fixture/mappings` maps no row, discussion or attachment endpoint and no bare `GET /sheets/{id}`, so a discovery
that read rows would hit the proxy's catch-all and fail `RequireAllMatched`. The privacy traps are
`e2e-trap@private.example` and `E2E-TRAP-CONTACT` in the contact column's options, in a column formula, in the row's
contact cell, its creator and a discussion on it, and in a multi-contact cell the preview did not ask for;
`E2E-TRAP-CELL`, `E2E-TRAP-SERIES` and `E2E-TRAP-HTML` in the dashboard's widgets; `E2E-TRAP-DISCUSSION` in the row's
discussion; and the row's cell text `Ship the runbook`. The test fails if any of them reaches an asset, and if the
preview or the tool result shows a contact, the address or the discussion.

`fixture/remove` empties the Finance workspace, removing Invoices. `fixture/break` renames Project tracker.

Source (read 2026-12-21): Smartsheet's published OpenAPI reference,
https://developers.smartsheet.com/_bundle/api/smartsheet/openapi.yaml ("Smartsheet OpenAPI Reference", OpenAPI 3.0.3,
version 2.0.0), for every path, query parameter and response shape (`list-workspaces`, `get-workspace-children`,
`get-folder-children`, `columns-listOnSheet`, `list-crosssheet-references`, `getReportScope`, `get-sight`, `row-get`,
`update-rows`, `getSheet`, the `Error` schema and error code 4003 for the rate limit). The file states no licence;
Smartsheet's Developer Program Agreement (https://www.smartsheet.com/legal/developer-program-agreement) governs use of
the API. The mappings here are written by hand from it, and none of the file is copied. Check them against it when
updating the fake.
