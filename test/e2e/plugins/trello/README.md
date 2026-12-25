# trello

The fake is the stack's HTTPS proxy (`fakes/proxy`), serving WireMock mappings for `https://api.trello.com/1`. The
plugin has no endpoint setting, so it reaches the fake through `HTTPS_PROXY`. Every mapping matches the
`Authorization: OAuth oauth_consumer_key="e2e-trello-key", oauth_token="e2e-trello-token"` header, the path and
each query parameter the plugin sends.

| Request | Fixture |
|---|---|
| `GET /members/me/organizations` | Data Platform (with a description) and Marketing (none) |
| `GET /organizations/{id}/boards?filter=open` | Pipeline incidents (two-line description, `org`) and Datasets (`org`) in Data Platform, with a private board that is left out and never read further; Campaign calendar (`public`) in Marketing |
| `GET /boards/{id}/lists?filter=open` | lists out of position order, with a fractional position |
| `GET /boards/{id}/labels` | two named labels and an unnamed one on Pipeline incidents; 52 labels on Campaign calendar |
| `GET /boards/{id}/customFields` | Pipeline incidents in the form Trello's API sends (name, pos and options at the top level); Datasets in the form the OpenAPI document's `CustomField` schema gives (under `display`, with a string `pos`) |
| `GET /boards/{id}/members?fields=fullName` | members with an email address and username the plugin must drop |
| `fixture/tools` | the board and Triage list reads, `POST /cards` with the exact query, and the new card's read and `PUT ?closed=true` for the undo |
| `fixture/preview` | the board's scope read, every list including a closed one, and `GET /boards/{id}/cards/open` with two cards carrying descriptions the plugin never asked for |

`fixture/mappings` maps no card, action, checklist or attachment request, so a discovery that read one would hit
the proxy's catch-all and fail `RequireAllMatched`. Member answers carry `e2e-trap@private.example` and usernames
starting `e2etrap`, and preview cards carry `E2E-TRAP-DESC`; the test fails if any reaches an asset or the preview.

`fixture/remove` empties Marketing's board list. `fixture/break` changes the description of Pipeline incidents.

Sources (read 2026-12-21): Atlassian's published Trello OpenAPI document,
https://developer.atlassian.com/cloud/trello/swagger.v3.json, for every path, query parameter and object shape
(`get-members-id-organizations`, `get-organizations-id-boards`, `get-boards-id-lists`, `get-boards-id-labels`,
`get-boards-id-customfields`, `get-boards-id-members`, `get-boards-id-cards-filter`, `get-lists-id`, `get-cards-id`,
`post-cards`, `put-cards-id`, `post-cards-id-actions-comments`, `get-boards-id-boardid-actions`, and the
`Organization`, `Board`, `TrelloList`, `Label`, `CustomField`, `CustomFieldItems`, `Card` and `Action` schemas); and
the REST API guides it links for what the document leaves loose: custom fields
https://developer.atlassian.com/cloud/trello/guides/rest-api/getting-started-with-custom-fields/, rate limits
https://developer.atlassian.com/cloud/trello/guides/rest-api/rate-limits/ and authorization
https://developer.atlassian.com/cloud/trello/guides/rest-api/authorization/. Check these when updating the fake.
