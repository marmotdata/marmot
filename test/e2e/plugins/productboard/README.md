# productboard

The fake is the stack's HTTPS proxy (`fakes/proxy`), serving WireMock mappings for `https://api.productboard.com/v2`.
The plugin has no endpoint setting, so it reaches the fake through `HTTPS_PROXY`. Every API mapping matches
`Authorization: Bearer e2e-productboard-token` and the path; entity listings also match `type[]` and the exact
`fields[]` set the plugin asks for, so a request for `owner` misses every mapping.

| Request | Fixture |
|---|---|
| `GET /entities/configurations` | product (with the custom field Business unit), component, feature and subfeature (with Effort), initiative, objective, keyResult, releaseGroup, release, company and user |
| `GET /entities?type[]=product` (two pages) | Payments (description, team) and Archive (archived) |
| `GET /entities?type[]=component` | Checkout under Payments, Fraud rules under Checkout |
| `GET /entities?type[]=feature` (two pages) | One-click checkout (HTML description with a mailto link, an email address and a script; linked to the release 2027 Q1), Velocity limits, Refund API (straight under Payments), Old wallet (archived) and Legacy export (under Archive) |
| `GET /entities?type[]=subfeature` | Apple Pay button under One-click checkout |
| `GET /entities?type[]=objective`, `keyResult` | Grow conversion, linked to Velocity limits from the objective's side; its key result |
| `GET /entities?type[]=releaseGroup`, `release` | Quarterly releases and its release 2027 Q1 |
| `GET /jira-integrations`, `GET /jira-integrations/{id}/connections` | One integration connecting One-click checkout to PAY-12, Refund API to PAY-40 and the archived Old wallet to PAY-3 |
| `GET /entities/{id}`, `GET /entities/fields/status/values`, `POST /entities`, `DELETE /entities/{id}`, `PATCH /entities/{id}` (`fixture/tools`) | the reads the tools make up the hierarchy; the POST's body must create Card testing alerts under Fraud rules with status Planned and the PATCH's must set only One-click checkout's status to Done |

Every entity carries an owner with the email `e2e-trap-owner@private.example` and source metadata naming
`e2e-trap-system`. `GET /notes` (a note quoting a customer's email), `GET /members` and the company and user entity
listings are mapped as traps: the test fails if the proxy journal shows any request for them, or for `fields[]=owner`,
and if any trap value reaches an asset or the stored description.

`fixture/remove` drops Velocity limits from the feature listing. `fixture/break` renames Payments.

Sources (read 2026-12-21): Productboard's published OpenAPI description of the Entities API v2,
https://developer.productboard.com/v2/openapi/entities.yaml (OpenAPI 3.1.1, version 2.0.0, licence "proprietary", terms
https://www.productboard.com/msa/), for `listEntityConfigurations`, `listEntities`, `getEntity`, `createEntity`,
`updateEntity`, `deleteEntity`, `performEntitiesSearch` and `listEntityFieldValues` and the `Entity`, `Configuration`,
`EntityRelationship`, `StatusFieldValue`, `TimeframeFieldValue` and error schemas; the OpenAPI description embedded in
https://developer.productboard.com/reference/listjiraintegrations.md and
https://developer.productboard.com/reference/listjiraintegrationconnections.md (licence "Proprietary") for the Jira
integration listings; and https://developer.productboard.com/reference/pagination.md and rate-limits.md for `links.next`
and `Retry-After`. The mappings are written by hand from those shapes; no part of the vendor's files is copied here.
Check these when updating the fake.
