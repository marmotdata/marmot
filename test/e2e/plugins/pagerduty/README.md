# pagerduty

The fake is the stack's HTTPS proxy (`fakes/proxy`), serving WireMock mappings for `https://api.pagerduty.com`.
The plugin has no endpoint setting, only a region, so it reaches the fake through `HTTPS_PROXY`.

Each mapping matches:

- the `Authorization: Token token=e2e-pagerduty-key` header (a REST API key; a connected pipeline sends `Bearer`);
- the `Accept: application/vnd.pagerduty+json;version=2` header;
- `limit` (100) and `offset` on every list, and `include[]=integrations` on the service list.

| Request | Fixture |
|---|---|
| `GET /teams` | two pages: Payments (offset 0, `more: true`), then Platform and the private team Security (offset 1), whose `default_role` is `none` and which the plugin must leave out |
| `GET /escalation_policies` | Payments on-call, two levels: the Payments primary schedule, then Ada Lovelace |
| `GET /schedules` | Payments primary, with a rendered final schedule naming who is on call, which the plugin must not read |
| `GET /services?include[]=integrations` | Checkout API (status `critical`, a Datadog Events API v2 integration with an integration key), Payments DB (two teams, support-hours urgency), Legacy batch (disabled, an email integration with an integration email), and Breach desk, which belongs only to Security and must be left out |
| `GET /business_services` | Online store, owned by Payments |
| `GET /service_dependencies/technical_services/{id}` | Payments DB supports Checkout API; Checkout API supports Online store; PEXT999, a service the key cannot list, supports Checkout API |
| `GET /service_dependencies/business_services/PBIZ001` | Checkout API supports Online store |

`fixture/remove` drops Legacy batch from the service list. `fixture/break` redescribes Checkout API and drops Payments DB.

Source: PagerDuty's published OpenAPI description of the REST API v2,
https://github.com/PagerDuty/api-schema/blob/main/reference/REST/openapiv3.json, and its pagination guide at
https://developer.pagerduty.com/docs/pagination (classic `limit`, `offset` and `more`). The bodies carry the fields
the schema lists for each object, references as `{id, type, summary, self, html_url}`. Check these when updating the fake.
