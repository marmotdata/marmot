# prefect

A self-hosted Prefect 3.9.8 server (`prefect server start`, SQLite) from the pinned `prefecthq/prefect` image.

`fixture/seed.py` seeds it through the Prefect client inside the container: it runs the two flows in `fixture/flows.py` once (orders-etl: extract → transform → load, with `io` tags on two tasks; cleanup: purge), creates a `process` work pool and gives orders-etl a deployment `nightly` with a description, an `etl` tag, an entrypoint and an active cron schedule. `seed.py break` changes the deployment description; `seed.py remove` deletes the cleanup flow; `seed.py fail` runs the always-failing `broken` flow after the catalog checks, and the test reads the exception it raised from the run history.

`tools_test.go` drives the built plugin through `fixture/toolcall` (copied from the rocketchat fixture), since the OSS server has no endpoint for tools or triggers. After the catalog checks, `seed.py tools` gives the always-failing `broken` flow an `on-demand` deployment. The test pauses `orders-etl/nightly` and resumes it through the undo, triggers a run of it and cancels it (no worker runs, so it waits scheduled), reads a run, and watches `broken/on-demand` while a run triggered through the tool is executed in the container with `prefect flow-run execute` and fails.

Removal asserts what web/docs/docs/MRNs/index.md documents: the deleted flow's Pipeline and Task assets are deleted with their edges.

Limits: the seeded flows materialise no assets, so asset event lineage (FEEDS/PRODUCES to tables and buckets) is covered by unit tests against events captured from this server, not here, because the edges' other ends are assets no plugin in this stack catalogues; task assets come only from a flow's latest run.
