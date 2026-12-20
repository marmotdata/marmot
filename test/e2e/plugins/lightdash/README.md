# lightdash

The fake is the stack's HTTPS proxy (`fakes/proxy`), serving WireMock mappings for `https://lightdash.example.com`.
Every mapping matches `Authorization: ApiKey ldpat_e2e_lightdash_token`, `Accept: application/json` and the path, and
answers in Lightdash's `{"status":"ok","results":...}` envelope.

The real `lightdash/lightdash` image is about 3 GB compressed for amd64 and compiles a dbt project against a warehouse
at start, so the fixture is a fake rather than a running Lightdash.

| Endpoint | Fixture |
|---|---|
| `GET /api/v1/org` | the organization Jaffle Co |
| `GET /api/v1/org/projects` | Jaffle shop (`DEFAULT`, PostgreSQL) and a `PREVIEW` copy, which is never read |
| `GET /api/v1/projects/<project>` | the PostgreSQL connection at `pg.e2e.internal:5432`, database `jaffle`, and a GitHub dbt connection, without secrets as Lightdash returns them |
| `GET /api/v1/projects/<project>/explores` | `customers`, `orders` and `payments`, which failed to compile |
| `GET /api/v1/projects/<project>/explores/<name>` | `orders` on the `fct_orders` relation joining `customers`, with time-interval dimensions; `customers` |
| `GET /api/v1/projects/<project>/spaces` | Shared and Finance inside it |
| `GET /api/v1/projects/<project>/charts` | Orders by status, Customer count and a SQL runner chart, which is skipped |
| `GET /api/v2/projects/<project>/saved/<chart>` | the two explore charts and Revenue tile, a chart saved inside the dashboard that only its tile names |
| `GET /api/v1/projects/<project>/dashboards`, `GET /api/v2/projects/<project>/dashboards/<dashboard>` | Overview with two chart tiles and a markdown tile |

`fixture/remove` drops Customer count from the chart list. `fixture/break` changes the `orders` explore's label and the
type of `orders.status`.

Source: Lightdash's published OpenAPI definition, version 3.553.9,
https://github.com/lightdash/lightdash/blob/main/packages/backend/src/generated/swagger.json (`GetMyOrganization`,
`ListOrganizationProjects`, `GetProject`, `GetExplores`, `GetExplore`, `ListSpacesInProject`, `ListChartsInProject`,
`getProjectSavedChart`, `getDashboards` and `getProjectDashboard`). Check these when updating the fake.
