# mixpanel

The fake is the stack's HTTPS proxy (`fakes/proxy`), serving WireMock mappings for `https://mixpanel.com` (the US
data residency) and `https://data.mixpanel.com`. The plugin has no endpoint setting, so it reaches the fake through
`HTTPS_PROXY`. Every mapping matches the basic `Authorization` header for
`e2e-marmot.mp-service-account:e2e-mixpanel-secret`, which is how a service account signs in.

| Request | Fixture |
|---|---|
| `GET /api/app/projects/4242/schemas` | three event schemas (Added To Cart with display name, tags, team contacts, an enum, a required property and a nullable type; Checkout Completed; Legacy Ping, hidden and dropped) and the `$user` profile schema |
| `GET /api/query/funnels/list?project_id=4242` | Checkout funnel (9070) and Signup funnel (7509) |
| `POST /api/query/cohorts/list?project_id=4242` | Power users (visible) and Churn risk (hidden, no description) |
| `POST`/`GET /api/query/engage`, `GET /api/query/events/properties/values`, `POST /api/query/jql`, `GET data.mixpanel.com/api/2.0/export` | profiles, property values, a JQL result and a raw export; the plugin must never call them |

Lexicon contacts carry email addresses, properties carry `examples` sample values, an event carries a `$source`
and cohorts carry their sizes. The test fails if any of them reaches an asset, or if a never-call endpoint is called.

`fixture/remove` drops Checkout Completed from Lexicon. `fixture/break` renames Checkout funnel.

Source: Mixpanel's published OpenAPI documents in `https://github.com/mixpanel/docs/tree/main/openapi` (read
2026-12-21): `lexicon-schemas.openapi.yaml` (`list-all-schemas-for-project`, `Schema`, `SchemaEntry`,
`ListSchemasResponse`) and `query.openapi.yaml` (`funnels-list-saved`, `cohorts-list`, `engage-query`, `/jql`,
`/events/properties/values`) and `export.openapi.yaml` (the `data` server and `/export`), each stating the MIT
licence in `info.license`. Example values in property
schemas follow the example on `reference/lexicon-schemas-api.mdx` in the same repository. Only object shapes were
transcribed into hand-written mappings. Check these when updating the fake.
