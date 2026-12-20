# fivetran

The fake is the stack's HTTPS proxy (`fakes/proxy`), serving WireMock mappings for `https://api.fivetran.com`.
The plugin has no endpoint setting, so it reaches the fake through `HTTPS_PROXY`.

Each mapping matches the basic auth header for `fivetran_e2e_key:fivetran_e2e_secret`, `Accept: application/json`,
the path and, for list endpoints, `limit=100` and the `cursor` or its absence.

| Endpoint | Fixture |
|---|---|
| `GET /v1/groups` | two pages: `warehouse` (`decent_dropsy`), then `lake` (`lavish_lobster`) |
| `GET /v1/destinations/<id>` | `warehouse` is Snowflake, database `ANALYTICS`; `lake` answers 404 `NotFound_Destination` |
| `GET /v1/groups/<id>/connections` | `warehouse`: a PostgreSQL connection `shop_pg` and a paused Salesforce connection; `lake`: none |
| `GET /v1/connections/<id>` | the two connections with their config, secrets masked as Fivetran masks them |
| `GET /v1/connections/<id>/schemas` | `shop_pg`: `public.orders`, `public.customers`, a disabled `public.audit_log` and a disabled `staging` schema; Salesforce: `Account` in history mode, with its columns inline and no column settings |
| `GET .../schemas/public/tables/<table>/columns` | `orders` (one hashed, one disabled column) and `customers` |

`fixture/remove` disables `public.customers`. `fixture/break` renames the destination column of `orders.email`.

Source: Fivetran's published OpenAPI definition, https://fivetran.com/docs/rest-api/api-reference/open-api-definition
(`file_v1.json`: `GroupResponse`, `snowflake_DestinationExtendedResponse`, `ConnectorResponse`,
`postgres_ConnectorResponseV1`, `StandardConfigResponse`, `TableColumnsConfigResponse` and the `code`/`data`
envelope). Check these when updating the fake.
