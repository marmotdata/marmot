# gitbook

The fake is the stack's HTTPS proxy (`fakes/proxy`), serving WireMock mappings for `https://api.gitbook.com`.
The plugin has no endpoint setting, so it reaches the fake through `HTTPS_PROXY`. Every mapping matches the
`Authorization: Bearer e2e-gitbook-token` header, which is how a personal access token is sent.

| Request | Fixture |
|---|---|
| `GET /v1/orgs` | organization E2E Acme |
| `GET /v1/orgs/e2eorg1/collections` | Engineering, and Runbooks nested in it |
| `GET /v1/orgs/e2eorg1/spaces` | two pages through `next.page`: Handbook (public, Git Sync to GitHub), On-call (share-link), a deleted space and Reorganization, whose default access is `null` and which the plugin must leave out |
| `GET /v1/orgs/e2eorg1/members` | two people and a service account, each with an email and photo (traps) |
| `GET /v1/orgs/e2eorg1/sites`, `/sites/{id}/site-spaces` | a public site publishing Handbook and a share-link site publishing On-call |
| `GET /v1/spaces/{id}/content` | page trees: Welcome with Setup under it, group Guides with Deploy, a link page; Escalation |
| `GET /v1/spaces/{id}/content/page/{id}?format=document` | JSON documents with a heading, marks, page links, a user mention and a table with a users column |

Published addresses carry `E2E-TRAP-SHARE-TOKEN` in a query or path, and the user mention and table cells name
`e2etrapuser`; the test fails if any trap reaches an asset. Comments, change requests, permissions and Git Sync
installations have no mapping, so a call to any of them fails `RequireAllMatched`. Handbook's Git Sync folder URL
must yield a `REFERENCES` edge to `mrn://asset/repository/github/e2e-acme.handbook`, which nothing in the run
catalogues, so it is listed under `unresolved_lineage`.

`fixture/remove` drops Setup from Handbook's page tree. `fixture/break` renames Handbook.

Source: GitBook's published OpenAPI description of its REST API, `https://api.gitbook.com/openapi.json`, version
`0.0.1-beta` (read 2026-12-21; no licence is stated, and only object shapes were transcribed into hand-written
mappings), for paths, the bearer security scheme and object shapes: `List`, `Organization`, `Collection`, `Space`
with `GitSyncState`, `Revision` and `RevisionPage`, `JSONDocument` with its `DocumentBlock*`, `DocumentInline*` and
`ContentRef*` schemas, `Site`, `SiteSpace`, `OrganizationMember` and `User`. Check these when updating the fake.
