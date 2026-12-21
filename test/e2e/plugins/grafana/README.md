# grafana

Grafana 13.4.0 and PostgreSQL 19.0 from the pinned images. Grafana has plugin preinstalls, update checks and reporting turned off so it makes no outbound calls.

The test seeds Grafana through the HTTP API as the admin, from `fixture/`:

- `datasources.json`: a default PostgreSQL data source (database in `jsonData`) and a Prometheus one, neither of whose servers exists, so Grafana only stores them; and Warehouse, a PostgreSQL data source pointing at the `postgres` container (`warehouse.sql` creates `grafshop.sales.orders` with three rows);
- `folder.json` and `library-panel.json`: folder Sales and a library panel in it;
- `dashboards/`: Orders overview in Sales (a SQL time series, a text panel, a collapsed row holding a SQL stat, the library panel), Warehouse orders in Sales (a stat counting `sales.orders` on Warehouse) and Platform health at the root (two gauges with the same title);
- `rule-group.json`: rule group warehouse in Sales, evaluated every 10 seconds, with the rule Orders present, which fires while `sales.orders` holds a row.

Before the Grafana pipeline runs, a postgresql pipeline catalogues the warehouse in the test's zone, and the test binds `postgres:5432`, the address Grafana uses, to that zone, so the Warehouse edges land on the catalogued table.

Discovery signs in with a token of a Viewer service account, the role the plugin's README asks for. The tools sign in with an Editor's token and run over the plugin protocol through `fixture/toolcall` (copied from the rocketchat test), because the OSS server has no endpoint for them.

The break step deletes the Metrics data source after seeding. Removal deletes the Platform health dashboard and asserts what web/docs/docs/MRNs/index.md documents: the dashboard and its two charts are deleted with their edges.

Limit: the Orders overview SQL panels' FEEDS edges point at PostgreSQL tables that are not in the catalog, so Marmot drops them; they are listed as unresolved lineage.
