# looker

The fake is the stack's HTTPS proxy (`fakes/proxy`), serving WireMock mappings for `https://looker.example.com`. The
plugin only accepts an https `base_url`, so the test points it at that host, which the proxy answers with its test CA.

The login mapping matches `POST /api/4.0/login` with no query and the client ID and secret in the form body. Every
other mapping matches `Authorization: token e2e-looker-access-token`, `Accept: application/json` and the path, plus
`limit=100&offset=0` for the model list and `fields=id,email,display_name` for users.

| Endpoint | Fixture |
|---|---|
| `GET /connections` | `snowflake_prod` (Snowflake, database `ANALYTICS`, schema `PUBLIC`) and `pg_shop` (PostgreSQL at `pg.e2e.internal`, database `shop`), passwords masked as Looker masks them |
| `GET /projects` | `ecommerce`, with an scp-style Git remote |
| `GET /lookml_models` | one page: `ecommerce` (explore `orders`, any connection) and `shop` (explore `accounts`, limited to `pg_shop`) |
| `GET /lookml_models/<model>/explores/<explore>` | `orders` on `marts.orders`, joining `customers` (`marts.customers`) and `buyer` from `users` with a Liquid-templated table; `accounts` on `public.accounts` |
| `GET /folders` | the Shared root, Finance and Marketing inside it, the Users root and a personal folder |
| `GET /looks`, `GET /looks/<id>` | Weekly orders (Finance), Accounts by plan (Marketing) and a Look in the personal folder, which is never read |
| `GET /dashboards`, `GET /dashboards/31` | Revenue (Finance) with a query tile, a Look tile and a text tile; a LookML dashboard, which is skipped |
| `GET /users/<id>` | user 21; user 22 answers 404, as a deleted user does |

`fixture/remove` drops Accounts by plan from the Look list. `fixture/break` changes the `orders` explore's description
and the type of `orders.status`.

Source: Looker's published API 4.0 OpenAPI definition, version 4.0.26.24,
https://github.com/looker-open-source/sdk-codegen/blob/main/spec/Looker.4.0.oas.json (`login`, `AccessToken`,
`DBConnection`, `Project`, `LookmlModel`, `LookmlModelExplore`, `LookmlModelExploreField`, `LookmlModelExploreJoins`,
`FolderBase`, `Look`, `LookWithQuery`, `Query`, `DashboardBase`, `Dashboard`, `DashboardElement` and `User`). Check
these when updating the fake.
