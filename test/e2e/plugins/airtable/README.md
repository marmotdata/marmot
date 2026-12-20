# airtable

The fake is the stack's HTTPS proxy (`fakes/proxy`), serving WireMock mappings for `https://api.airtable.com`.
The plugin has no endpoint setting, so it reaches the fake through `HTTPS_PROXY`. Every mapping matches the
`Authorization: Bearer e2e-airtable-token` header.

| Request | Fixture |
|---|---|
| `GET /v0/meta/bases` | Operations (`create`) with an `offset`, then Sales CRM (`read`) on the second page |
| `GET /v0/meta/bases/appE2eOps00000000/tables` | Projects (select, link, rollup, collaborator and formula fields; a grid and a form view), Tasks (link back and a lookup), Clients (linked to Projects both ways), Vendors (synced, with an `externalSyncSource` field) |
| `GET /v0/meta/bases/appE2eSales000000/tables` | Accounts with a kanban view |
| `GET /v0/appE2eOps00000000/tblE2eProjects000` (`fixture/preview`) | two records, loaded only for the preview call |
| `PATCH .../fields/fldE2ePName000000` (`fixture/tools`) | the field with its new description; the body must be exactly the new description |

`fixture/mappings` maps no records URL, so a discovery that read records would hit the proxy's catch-all and
fail `RequireAllMatched`. The preview records hold a collaborator with the email `e2e-trap@private.example` and a
name holding `E2E-TRAP-RECORD`; the test fails if either reaches an asset, and if the preview shows the email.

`fixture/remove` drops Vendors from the Operations schema. `fixture/break` redescribes Projects.

Airtable publishes no downloadable OpenAPI description, so the mappings are hand-written from its Web API
reference (read 2026-12-20): list bases https://airtable.com/developers/web/api/list-bases (`bases`, `id`, `name`,
`permissionLevel`, `offset`), get base schema https://airtable.com/developers/web/api/get-base-schema (`tables`
with `id`, `name`, `description`, `primaryFieldId`, `fields`, `views`), the field model
https://airtable.com/developers/web/api/field-model (the `options` of each field type), update field
https://airtable.com/developers/web/api/update-field, list records https://airtable.com/developers/web/api/list-records
and errors https://airtable.com/developers/web/api/errors. Check these when updating the fake.
