# prefect

A self-hosted Prefect 3.9.6 server (`prefect server start`, SQLite) from the pinned `prefecthq/prefect` image.

`fixture/seed.py` seeds it through the Prefect client inside the container: it runs the two flows in `fixture/flows.py` once (orders-etl: extract → transform → load, with `io` tags on two tasks; cleanup: purge), creates a `process` work pool and gives orders-etl a deployment `nightly` with a description, an `etl` tag, an entrypoint and an active cron schedule. `seed.py break` changes the deployment description; `seed.py remove` deletes the cleanup flow.

Removal asserts what web/docs/docs/MRNs/index.md documents: the deleted flow's Pipeline and Task assets are deleted with their edges.

Limits: the self-hosted server has no Assets API, so materialisation lineage (FEEDS/PRODUCES to tables) is not covered; task assets come only from a flow's latest run.
