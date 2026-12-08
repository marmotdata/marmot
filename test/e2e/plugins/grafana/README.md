# grafana

Grafana 12.3.1 from the pinned image, with plugin preinstalls, update checks and reporting turned off so it makes no outbound calls.

The test seeds it through the HTTP API as the admin, from `fixture/`:

- `datasources.json`: a default PostgreSQL data source (database in `jsonData`) and a Prometheus one (neither server exists; Grafana only stores them);
- `folder.json` and `library-panel.json`: folder Sales and a library panel in it;
- `dashboards/`: Orders overview in Sales (a SQL time series, a text panel, a collapsed row holding a SQL stat, the library panel) and Platform health at the root (two gauges with the same title).

The plugin signs in with a token of a Viewer service account, the role its README asks for.

The break step deletes the Metrics data source after seeding. Removal deletes the Platform health dashboard and asserts what web/docs/docs/MRNs/index.md documents: the dashboard and its two charts are deleted with their edges.

Limit: the SQL panels' FEEDS edges point at PostgreSQL tables that are not in the catalog, so Marmot drops them; they are covered only through `lineage_created`.
