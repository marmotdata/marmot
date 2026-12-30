# dagster

A Dagster 1.13.35 webserver, built from `python:3.14.11-slim` (pinned by digest) with Dagster from PyPI, serving the code location in `fixture/defs.py` through `fixture/workspace.yaml` (location `shop`). `fixture/dagster.yaml` sets the instance's run coordinator to `DefaultRunCoordinator`, so a launched run starts straight from the webserver without a daemon.

The fixture covers:

- two software-defined assets, `raw_orders` (text and URL metadata, a table schema) and `orders_clean` (depends on `raw_orders`, column lineage, `dagster/table_name` naming a DuckDB table);
- an asset job `orders_job` and an op job `cleanup_job` with two ops, tags, a schedule and a sensor; op `list_files` takes config (`fail`, `delay_seconds`) for the tools test, and `raw_orders` records `row_count` when it is materialised, neither of which discovery reports;
- no runs while TestDagster runs, so no run history or run summary metadata there.

The test changes the definitions by touching a marker file in the container and calling the `reloadRepositoryLocation` mutation: `/tmp/e2e-remove` drops `cleanup_job` with its schedule and sensor, and `/tmp/e2e-break` changes `raw_orders`' description.

TestDagsterTools runs after discovery, so the runs it launches never reach the expectations of TestDagster. It drives the tools and the run_failed trigger over the plugin protocol through `fixture/toolcall`, a small Go command that opens the built plugin the way the host does, because the OSS server has no endpoint for them. It reloads the location without the removal marker to bring `cleanup_job` back, then checks an allow-list refusal, `nightly_cleanup` and `cleanup_sensor` each started and stopped again through the undo, a run config Dagster refuses, a launch that fails and is reported by the watch and returned by list_runs and get_run_logs, a discovery in a zone of its own that has the exception on that run, its re-execution from failure, a long run terminated, and an `orders_job` run whose `raw_orders` materialization get_asset_materializations returns.

Removal asserts what web/docs/docs/MRNs/index.md documents: the job's Pipeline asset and its two Task assets are deleted with their edges.

Limits: the trigger check waits for the plugin's one-minute poll; the edge from `orders_clean` to its DuckDB table is sent but not stored, because no DuckDB asset exists in the catalog; it shows only in `lineage_created`.
