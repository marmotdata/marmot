# dagster

A Dagster 1.13.35 webserver, built from `python:3.14.11-slim` (pinned by digest) with Dagster from PyPI, serving the code location in `fixture/defs.py` through `fixture/workspace.yaml` (location `shop`).

The fixture covers:

- two software-defined assets, `raw_orders` (text and URL metadata, a table schema) and `orders_clean` (depends on `raw_orders`, column lineage, `dagster/table_name` naming a DuckDB table);
- an asset job `orders_job` and an op job `cleanup_job` with two ops, tags, a schedule and a sensor;
- no runs, so no run history or run summary metadata.

The test changes the definitions by touching a marker file in the container and calling the `reloadRepositoryLocation` mutation: `/tmp/e2e-remove` drops `cleanup_job` with its schedule and sensor, and `/tmp/e2e-break` changes `raw_orders`' description.

Removal asserts what web/docs/docs/MRNs/index.md documents: the job's Pipeline asset and its two Task assets are deleted with their edges.

Limit: the edge from `orders_clean` to its DuckDB table is sent but not stored, because no DuckDB asset exists in the catalog; it shows only in `lineage_created`.
