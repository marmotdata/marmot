# superset

Apache Superset 6.1.0, built from the pinned image with `psycopg2-binary` 2.9.10 added (the image ships no database drivers), started with `db upgrade`, `fab create-admin` and `init`, and a PostgreSQL 17 warehouse (`fixture/warehouse.sql`) behind it. `fixture/superset_config.py` sets a test secret and turns CSRF off for the REST API.

The test signs in through `/api/v1/security/login` and creates what `fixture/content.json` declares: the warehouse connection, a physical dataset (orders) and a virtual one (big_orders, SQL joining two tables), a published dashboard with a slug and a draft one, and three charts (two on the published dashboard, one on none). The ids Superset assigns are substituted into `expected.json`.

The break step sets the Sales dashboard back to draft. Removal deletes the chart on no dashboard and asserts what web/docs/docs/MRNs/index.md documents: its asset and edge are deleted.

Limits: the tagging system is off, so user tags are not covered; the native table FEEDS edges point at PostgreSQL tables that are not in the catalog and are dropped; the virtual dataset's columns are not asserted.
