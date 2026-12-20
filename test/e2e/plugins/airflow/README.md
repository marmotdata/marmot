# airflow

Airflow 2.11.2 and Airflow 3.4.1 from pinned images. The plugin reads `/api/v1` on Airflow 2 and `/api/v2` on Airflow 3, finding which by itself. For Airflow 2 the container migrates its SQLite database, creates an admin, parses `fixture/dags/shop.py` once with `airflow dags reserialize` and serves the webserver with basic auth. No scheduler runs, so there are no DAG runs and no run history.

`fixture/dags/shop.py` defines orders_etl (three tasks in a chain, retries on one, outlets to a PostgreSQL table and an S3 location), orders_report (scheduled on the PostgreSQL dataset, with an outlet to a scheme-less Airflow dataset) and cleanup (one task). `E2E_PREFIX`, set by the test, makes the PostgreSQL and S3 dataset names unique to the run, because their MRNs carry no zone.

TestAirflow sets every discovery flag explicitly. TestAirflowDefaults leaves them out and expects the same assets, because the flags are documented as defaulting to true. The break step unpauses orders_etl. Removal deletes DAG cleanup through the REST API and asserts what web/docs/docs/MRNs/index.md documents: its Pipeline and Task assets are deleted with their edges.

TestAirflow3 runs the same DAGs in Airflow 3's SDK (`airflow3/dags/shop.py`) on Airflow 3.4.1 (`airflow3/compose.yml`, simple auth manager, JWT sign-in) against `expected_airflow3.json`, with only the connection settings; it runs before the Airflow 2 tests and brings its container down when done, and uses its own dataset prefix because the PostgreSQL and S3 assets carry no zone. The break step unpauses orders_etl there too.

TestAirflowTools, and the end of TestAirflow3, run the tools and the dag_run_failed trigger over the plugin protocol through `fixture/toolcall`, a small Go command that opens the built plugin the way the host does, because the OSS server has no endpoint for them. On DAG orders_report, which the break step leaves alone, they check an allow-list refusal, an unpause and its undo, a trigger whose run then shows in the run list, a dag_run_failed event once the test fails that run's task and the run through the REST API (no scheduler runs, so the run would otherwise stay queued), and a clear of the failed task. They run after discovery, so the triggered run never reaches the discovery expectations.

Limits: no run history on Airflow 2; the trigger check waits for the plugin's one-minute poll.
