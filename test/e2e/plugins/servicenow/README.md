# servicenow

The fake is the stack's HTTPS proxy (`fakes/proxy`), serving WireMock mappings for `https://e2e-shop.service-now.com`.
An instance URL is always HTTPS on ServiceNow's domain, so the plugin reaches the fake through `HTTPS_PROXY`.

Each mapping matches:

- `Authorization: Basic` for `e2e.integration` / `e2e-servicenow-pass` and `Accept: application/json`;
- the exact `sysparm_query`, `sysparm_fields`, `sysparm_limit` (500), `sysparm_offset` and
  `sysparm_exclude_reference_link=true` the plugin sends.

| Request | Fixture |
|---|---|
| `GET /api/now/table/cmdb_ci_business_app` | Online Store, supported by Payments Support |
| `GET /api/now/table/cmdb_ci_service_auto` | Checkout API (`cmdb_ci_service_discovered`), supported by Payments Support and managed by Platform Ops |
| `GET /api/now/table/service_offering` | Checkout API Gold, whose parent is Checkout API |
| `GET /api/now/table/cmdb_ci_db_instance` | orders-pg (PostgreSQL, with an FQDN and port), billing-mssql (no FQDN or IP address) and billing, a `cmdb_ci_db_mssql_database` row the instance table returns |
| `GET /api/now/table/cmdb_ci_db_catalog` | orders (`cmdb_ci_postgresql_schema`) |
| `GET /api/now/table/cmdb_ci_server` | two pages joined by a `Link` header: web-01, then orders-db-01 at offset 500 |
| `GET /api/now/table/cmdb_ci_cluster` | payments-k8s |
| `GET /api/now/table/cmdb_rel_ci` | `parentIN` the ten CIs: Depends on, Runs on, Contains and Members relationships, one to a CI outside the run and one of an unmapped type |
| `GET /api/now/table/kb_knowledge` | two published articles, one with HTML and a script element, one long enough to be cut |

`fixture/remove` drops payments-k8s from the cluster list and the relationship read. `fixture/break` redescribes
Checkout API.

Source: ServiceNow's REST API reference for the Table API (`GET /now/table/{tableName}`: the `result` envelope,
`sysparm_query`, `sysparm_fields` with dot-walked fields, `sysparm_limit`, `sysparm_offset`,
`sysparm_exclude_reference_link`, and the `Link` header with `first`, `prev`, `next` and `last`),
https://www.servicenow.com/docs/bundle/zurich-api-reference/page/integrate/inbound-rest/concept/c_TableAPI.html,
and the CMDB class and relationship reference for the class names and relationship type names,
https://www.servicenow.com/docs/bundle/zurich-servicenow-platform/page/product/configuration-management/reference/cmdb-tables-details.html
(read 2026-12-20). Check these when updating the fake.
