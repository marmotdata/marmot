# datadog

The fake is the stack's HTTPS proxy (`fakes/proxy`), serving WireMock mappings for `https://api.datadoghq.com`.
The plugin has no endpoint setting, only a site, so it reaches the fake through `HTTPS_PROXY`.

Each mapping matches the `DD-API-KEY: e2e-datadog-api-key` and `DD-APPLICATION-KEY: e2e-datadog-application-key`
headers (a connected pipeline sends `Authorization: Bearer` instead) and the paging parameters the plugin sends.

| Request | Fixture |
|---|---|
| `GET /api/v2/team` | Payments and Data platform |
| `GET /api/v2/catalog/entity?include=schema&includeDiscovered=true` | services checkout-api (full v3 definition: links, contacts, additional owner, PagerDuty integration) and orders-worker, datastore orders-db, queue order-events, system shop, payments-gateway (found in traces, no definition) and storefront (custom kind `frontend`, which the plugin skips) |
| `GET /api/v2/catalog/relation?includeDiscovered=true` | depends-on, dependency-of (a duplicate), part-of and has-part relations, a team ownership relation and a dependency on ghost-service, which is not catalogued |
| `GET /api/v1/monitor` | 2001 on checkout-api (state Alert), 2002 on orders-worker, 2003 with no service tag |
| `GET /api/v1/slo` | Checkout availability, a monitor SLO on monitor 2001 |
| `GET /api/v1/dashboard` | Checkout overview |
| `GET /api/v1/notebooks?include_cells=false` | Checkout outage postmortem |

`fixture/remove` drops orders-worker from the entity list. `fixture/break` redescribes checkout-api and drops orders-db.

Source: Datadog's published OpenAPI descriptions in DataDog/datadog-api-client-go,
https://github.com/DataDog/datadog-api-client-go/tree/master/.generator/schemas (`v1/openapi.yaml` and
`v2/openapi.yaml`, read at commit e2572d42c5361e2c553a81b8d6ec3b47aa59d9ff). The bodies follow the schemas
`TeamsResponse`, `ListEntityCatalogResponse` with `EntityV3` definitions under `included`, `ListRelationCatalogResponse`,
the v1 `Monitor` array, `SLOListResponse`, `DashboardSummary` and `NotebooksResponse`. Check these when updating the fake.
