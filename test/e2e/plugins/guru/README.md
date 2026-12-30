# guru

The fake is the stack's HTTPS proxy (`fakes/proxy`), serving WireMock mappings for `https://api.getguru.com/api/v1`.
The plugin has no endpoint setting, so it reaches the fake through `HTTPS_PROXY`. Every mapping matches the basic
`Authorization` header for `e2e-docs@acme.example:e2e-guru-token`, which is how a user token is sent.

| Request | Fixture |
|---|---|
| `GET /collections` | Engineering (internal, manual) with a collection token and a default verifier's email, and `E2E-TRAP-LIMITED board papers`, which must be left out |
| `GET /groups`, `GET /collections/{id}/groups` | **All Members** with 40 people and a group of 20 of them; both may see Engineering, only the smaller one the board papers |
| `GET /folders?collection=…` | two pages through a `Link: <…&token=e2e-page-2>; rel="next-page"` header: the home folder and Runbooks, then Onboarding |
| `GET /folders/{id}/items?cardDetail=FULL` | home: Runbooks and Team charter; Runbooks: Databases (not in the folder list) and Restore a database; Onboarding: Restore a database again and Deploy; Databases: an archived card |
| `GET /search/query?q=boardCount = 0&showArchived=false` | Escalation checklist (needs verification, expired) and a card of the People collection, which the token's collection list does not hold |
| `GET /cards/{id}/comments` | a comment on Restore a database; the plugin must never call it |
| `fixture/tools`: `GET /cards/{id}/extended`, `PUT /cards/{id}/verify`, `PUT /cards/{id}/extended` | Deploy, Escalation checklist, the People card and who may see People; the update's body must carry the new content with the card's title and verifiers |

Every card carries an owner, a last verifier and verifiers with email addresses and profile pictures, a group verifier
with a member, a collaborator, a verification note and a comment count. Restore a database links Deploy by its full
address and Escalation checklist by a relative `/card/` link. The test fails if any email, picture, the collection token,
the collaborator, the group member, the note, the comment or the People card's text reaches an asset or its
documentation, and if the comments endpoint is ever called.

`fixture/limit` leaves Engineering to the smaller group alone. `fixture/remove` drops Deploy from Onboarding, the only folder holding it. `fixture/break` renames Team charter.

Source: Guru's published API reference, `https://developer.getguru.com/reference` (read 2026-12-21), which serves
each operation as an OpenAPI 3.1 document: `get:/v1/collections/getCollections`, `get:/v1/collections/getCollectionAccess`, `get:/v1/groups/getUserGroups`, `get:/v1/folders/getFolders`,
`get:/v1/folders/getFolderItems`, `get:/v1/search/query/search` with the Guru Query Language guide
(`https://developer.getguru.com/docs/guru-query-language`) for `boardCount`, `get:/v1/cards/getExtendedFact`,
`put:/v1/cards/verify`, `post:/v1/cards/unverifyFact`, `put:/v1/cards/updateExtendedFact` and the `Card`, `Folder`,
`FolderItem`, `CollectionModel`, `User`, `CardVerifier` and `Tag` schemas; paging from
`https://developer.getguru.com/docs/paging` and authentication from `https://developer.getguru.com/reference/authentication`.
No licence is stated; only object shapes were transcribed into hand-written mappings. Check these when updating the fake.
