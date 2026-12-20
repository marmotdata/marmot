# hightouch

The fake is the stack's HTTPS proxy (`fakes/proxy`), serving WireMock mappings for `https://api.hightouch.com`.
The plugin has no endpoint setting, so it reaches the fake through `HTTPS_PROXY`.

Each mapping matches `Authorization: Bearer hightouch_e2e_key`, `Accept: application/json`, the path under
`/api/v1` and the list query `limit=100`, `offset` and `orderBy=id`.

| Endpoint | Fixture |
|---|---|
| `GET /sources` | `warehouse` (Snowflake, database `ANALYTICS`) and `shop-pg` (PostgreSQL at `pg.e2e.internal`); no `hasMore`, as the reference documents none for this list |
| `GET /models` | two pages: a table model on `CRM.CONTACTS` and a dbt model on `ANALYTICS.MARTS.dim_accounts` (`hasMore: true`), then a SQL model and a table model on `orders` |
| `GET /destinations` | Salesforce and Facebook |
| `GET /syncs` | three syncs into Salesforce objects `Contact` (with an external ID, two standard and one static mapping), `Account` and `Lead`, and a disabled audience sync into Facebook that names no object |

`fixture/remove` deletes the `Lead` sync. `fixture/break` maps the `Contact` sync's `EMAIL` column to `EmailAddress`.

Source: Hightouch's published API reference, https://docs.hightouch.com/api-reference (the OpenAPI excerpts on
the List Sources, List Models, List Destinations and List Syncs pages: `Source`, `Model`, `Destination`, `Sync`,
the `data`/`hasMore` list envelope and the example sync configuration with `mode`, `object`, `mappings` and
`externalIdMapping`), read 2026-12-20. Check these when updating the fake.
