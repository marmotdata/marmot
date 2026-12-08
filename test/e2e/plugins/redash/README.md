# redash

Redash 8.0.0 (the pinned image's `latest` tag) with PostgreSQL 17 and Redis 8. The container creates its tables and a root user (`manage.py users create_root`) before starting the web server; no Celery worker runs, because the plugin only reads metadata.

The test reads the admin's API key from Redash's database and creates what `fixture/content.json` declares through the REST API: a PostgreSQL data source; Daily orders (published, tagged, scheduled, with a line chart), Customer lookup (draft, with a parameter) and Old query (archived); dashboard Sales (published, tagged, with the line chart, Customer lookup's default Table visualisation and a text widget) and dashboard Empty draft. Ids Redash assigns are substituted into `expected.json`.

The break step publishes Customer lookup. Removal archives Empty draft: the plugin skips archived dashboards by default, and web/docs/docs/MRNs/index.md says an asset a pipeline stops seeing is deleted.

Limits: Redash 8 is the newest image on Docker Hub, so the plugin's Redash 10+ paths (dashboards by id, id-slug URLs) are not covered; no query results exist, so `runtime` is not covered; table FEEDS edges are dropped because the PostgreSQL tables are not in the catalog.
