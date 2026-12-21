# amplitude

The fake is the stack's HTTPS proxy (`fakes/proxy`), serving WireMock mappings for `https://amplitude.com` and
`https://developer-api.amplitude.com`, the plugin's US hosts, so the test leaves `region` unset. Amplitude has no
self-hosted edition and no downloadable spec for these APIs, so the mappings are transcribed from its published
API reference.

Analytics mappings match HTTP Basic `e2e_api_key:e2e_secret_key`; Developer API mappings match
`Authorization: Bearer e2e_pat`. Every mapping matches `Accept: application/json` and the exact query the plugin
sends.

| Endpoint | Fixture |
|---|---|
| `GET /api/2/taxonomy/event` | Checkout Completed (owner given as an email), Sign Up, and a hidden, inactive Song Played |
| `GET /api/2/taxonomy/event-property` | one per event, matched on the form body `event_type=<name>`; 25 currency values to test the cap |
| `GET /api/2/taxonomy/user-property` | a PII-classified property, an enum, an IP address and a property with no type |
| `GET /v1/projects/424242/charts` | two pages by cursor, one chart archived |
| `GET /v1/projects/424242/charts/<id>?include_definition=true` | definitions naming events, `_active` and an unplanned event |
| `GET /api/3/cohorts` | two cohorts and an archived one; owners and viewers as emails, a property filter value |

Privacy traps: owner, creator, viewer and filter-value emails, and mappings for user search, user activity, chart
results, chart queries, cohort downloads and export, which the test fails on if the plugin calls any of them.

`fixture/remove` drops Lapsed listeners from the cohort list. `fixture/break` changes the description of Sign Up.

Sources (read on 2026-12-21): Taxonomy API https://amplitude.com/docs/apis/analytics/taxonomy ("Get all event
types", "Get event properties", "Get all user properties"); Behavioral Cohorts API
https://amplitude.com/docs/apis/analytics/behavioral-cohorts ("Get all cohorts", COHORT_OBJECT and its sample);
Developer API https://amplitude.com/docs/apis/developer (authentication, cursor pagination),
https://amplitude.com/docs/apis/developer/analytics/list-charts and
https://amplitude.com/docs/apis/developer/analytics/get-chart; Dashboard REST API
https://amplitude.com/docs/apis/analytics/dashboard-rest for the user search and user activity traps. Chart
definitions are documented as unstable, so their shape follows Amplitude's chart parameters (`event_type` objects)
and the plugin reads `event_type` wherever it appears. Check these when updating the fake.
