# metabase

Metabase v0.65.8.3 from the pinned image, with its H2 application database, sample content, tracking and update checks off.

The test runs the setup-token flow (`/api/setup`), signs in, adds the bundled Sample Database (`POST /api/database/sample_database`, a read-only SQLite file) and waits for its first sync, then creates what `fixture/content.json` declares through the REST API: collections Sales and Sales/EMEA; an MBQL question, a native SQL question, a model, a question built on the model and an archived question; dashboards Sales overview (three cards), Exec summary (one card and a text card) and an archived one. References in the file (`db:`, `table:`, `card:`) are resolved to the ids Metabase assigns, and those ids are substituted into `expected.json`.

The plugin signs in with the admin's username and password. The break step changes Order count's display to bar. Removal archives Exec summary: the plugin skips archived dashboards by default, and web/docs/docs/MRNs/index.md says an asset a pipeline stops seeing is deleted with its edges.

Limit: the FEEDS edges from Sample Database tables point at SQLite tables that are not in the catalog, so Marmot drops them; only the model-to-question FEEDS edge is stored.
