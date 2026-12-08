# airflow

Airflow 2.10.5 from a pinned image. The plugin reads Airflow's `/api/v1` REST API (its README asks for Airflow 2.0+, 2.4+ for datasets); Airflow 3 serves only `/api/v2`, so the test cannot use an Airflow 3 image. The container migrates its SQLite database, creates an admin, parses `fixture/dags/shop.py` once with `airflow dags reserialize` and serves the webserver with basic auth. No scheduler runs, so there are no DAG runs and no run history.

`fixture/dags/shop.py` defines orders_etl (three tasks in a chain, retries on one, outlets to a PostgreSQL table and an S3 location), orders_report (scheduled on the PostgreSQL dataset, with an outlet to a scheme-less Airflow dataset) and cleanup (one task). `E2E_PREFIX`, set by the test, makes the PostgreSQL and S3 dataset names unique to the run, because their MRNs carry no zone.

TestAirflow sets every discovery flag explicitly. TestAirflowDefaults leaves them out and expects the same assets, because the flags are documented as defaulting to true. The break step unpauses orders_etl. Removal deletes DAG cleanup through the REST API and asserts what web/docs/docs/MRNs/index.md documents: its Pipeline and Task assets are deleted with their edges.

Limits: no run history; Airflow 3 is not covered because the plugin does not speak its API.
