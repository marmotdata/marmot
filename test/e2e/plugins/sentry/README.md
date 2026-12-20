# sentry

The fake is the stack's HTTPS proxy (`fakes/proxy`), serving WireMock mappings for `https://de.sentry.io`, the EU
region address, set as the pipeline's `url`. The plugin only calls https addresses, so it reaches the fake through
`HTTPS_PROXY`.

Each mapping matches the `Authorization: Bearer e2e-sentry-token` header and, on every list, the `cursor` query
parameter: absent on a first page, Sentry's next cursor on a later one. Every list answers with Sentry's `Link`
header, whose `rel="next"` entry says `results="true"` only where another page follows.

| Request | Fixture |
|---|---|
| `GET /api/0/organizations/` | E2E Shop (configured) and Sandbox (not configured, never read further) |
| `GET .../e2e-shop/teams/` | two pages: Payments, then Platform at cursor `0:100:0` |
| `GET .../e2e-shop/projects/` | Checkout (Payments), Storefront (Payments and Platform), Batch jobs (no team, no platform) |
| `GET .../e2e-shop/repos/` | GitHub `e2e-shop/checkout`, GitLab `e2e-shop/web/storefront`, Bitbucket `e2e-shop/batch` |
| `GET .../e2e-shop/code-mappings/` | one mapping per project to its repository, Storefront's with empty roots |
| `GET .../e2e-shop/monitors/` | Nightly settlement (crontab, on Checkout, with check-in times) and Hourly export (interval, disabled, muted, on Batch jobs) |
| `GET .../e2e-shop/workflows/` | one alert with a last-triggered time, owned by team 4505001, on detector 8801 |
| `GET .../e2e-shop/detectors/` | detector 8801 on Checkout |

`fixture/remove` drops Storefront from the project list. `fixture/break` changes Checkout's platform and drops Batch
jobs.

Source: Sentry's published OpenAPI description, https://github.com/getsentry/sentry-api-schema (`openapi-derefed.json`
at commit d8e95f7, November 2026): the response schemas and examples of `listOrganizations`,
`listOrganizationTeams`, `listOrganizationProjects`, `listOrganizationRepos`, `listOrganizationCodeMappings`,
`listOrganizationMonitors`, `listOrganizationWorkflows` and `listOrganizationDetectors`, and Sentry's pagination guide
at https://docs.sentry.io/api/pagination/ (the `Link` header with `results` and `cursor`). Check these when updating
the fake.
