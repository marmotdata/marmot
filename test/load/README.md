# Load and profiling

Tools for finding where Marmot is slow: a seeder that builds a synthetic catalog at a fixed scale, k6 scenarios, opt-in
pprof on the metrics port, local Pyroscope and Grafana, and Postgres query statistics. Everything runs against a
throwaway Marmot from this checkout (the e2e stack) and nothing leaves the machine.

| Command | What |
|---|---|
| `make load` | fresh stack, seed scale S, k6 smoke profile (about two minutes); fails when the error rate passes 1% |
| `make profile` | fresh stack, seed scale M, an A/A pair, then every scenario at full rate with pprof and Postgres statistics per phase |

Both write to `.results/<time>/`. Requirements: Docker, Go and k6 2.x.

## Scales

The seeder (`seed/`, its own stdlib-only Go module; run Go commands there with `GOWORK=off`) writes through the public
API: assets in runs of 500 (one batch per run), lineage through `/api/v1/lineage/batch`, then owners, glossary links,
data products, knowledge entries and doc pages. The same `-scale` and `-seed` always give the same catalog
(`go run . -hash -scale M -seed 1` prints its digest); server ids and timestamps differ.

| | S | M | L |
|---|---|---|---|
| Assets | 10k | 100k | 500k |
| Lineage edges (normal) | 20k | 200k | 1M |
| Hubs | 1 × 1k | 3 × 5k | 5 × 20k |
| Diamond ladders (depth × width) | 8×2, 10×2 | 8×2, 12×2, 16×2, 10×3 | adds 20×2 |
| Cycles | 2 | 10 | 50 |
| Pipelines / job runs | 20 / 500 | 200 / 5k | 1k / 50k |
| Run history events | 10k | 100k | 1M |
| Glossary terms / tags | 200 / 100 | 2k / 500 | 10k / 2k |
| Users / teams / data products | 50 / 10 / 10 | 200 / 30 / 100 | 1k / 100 / 500 |
| Knowledge entries and doc pages | 100 | 1k | 5k |

Shapes: types are 60% Table, 15% View, 10% Topic, 5% Dashboard, 10% other; providers are skewed over 12; names mix
snake, Pascal, camel and upper case; tables have 5 to 40 columns (median 12); normal lineage runs layer to layer, so
chains are 1 to 4 deep, with Zipf(1.2) fan-out; a diamond ladder of depth d and width w has w^d source to sink paths;
20% of assets carry 1 to 3 terms and one term covers 10% of assets; 30% of assets have an owner. Job runs need
`-job-runs` and a Postgres for the pipelines to read (`fixture/`): 90% succeed, 8% fail and 2% are cancelled.

## Scenarios

`k6/main.js` reads the target from the e2e env file (`MARMOT_E2E_TARGET`, else
`test/e2e/stack/.stack[-$E2E_STACK_NAME]/env`) and the catalog the seeder wrote. Every request carries a `name` tag.

| Scenario | Full profile | What it loads |
|---|---|---|
| `search` | 20/s, 3 min | free text by selectivity, type, provider, tag and metadata wildcard filters, counts with offsets |
| `lineage` | 5/s, 3 min | hubs, chains, cycles and every diamond ladder at depth 5, 10 and 25 |
| `glossary` | 10/s, 2 min | list, get, search, children, assets of a term (including the 10% term) |
| `mcp` | 5 calls/s, 2 min | `search`, `discover_data`, `fetch`, `get_lineage`, `trace_lineage`, `lookup_term` |
| `ui` | 15/s, 2 min | the calls of the home, search, asset and lineage pages |
| `ingest_100`, `ingest_1000` | 10 runs each | one batch of N assets plus N edges per run; `ingest_ms_per_asset` |
| `plugin_runs` | 4 pipelines × 3 rounds | the postgresql plugin over a 5,000-object Postgres, concurrently |

Request scenarios use `constant-arrival-rate`. The smoke profile runs everything at once at lower rates for 90 s,
with plugin runs against a two-table Postgres so they finish in time, and has the only thresholds: an error-rate
ceiling and checks. Each run writes the k6 summary as JSON. `DURATION` and `ITERATIONS` shorten a run.

## Profiling

Set `metrics.pprof.enabled` (here through `stack.env`, loaded by the stack's `E2E_EXTRA_ENV`) and Marmot serves
`/debug/pprof/` on the metrics port only, with mutex and block profiling on. `run.sh profile` runs each scenario as its
own phase. Per phase it resets `pg_stat_statements` and the table and index counters, starts k6, waits `WARMUP`
seconds, takes `CAPTURE` seconds of CPU, mutex, block and allocation profiles plus heap and goroutine snapshots
(`<run>-<phase>-<kind>.pprof`), then saves `pg_stat_statements`, `pg_stat_user_tables`, `pg_stat_user_indexes` and
`pg_stat_database` as CSV and the database log for the phase. For profiling runs, `scripts/pg.sh explain-on` also
loads `auto_explain` (plans of statements over 100 ms, with analyze and buffers, no per-node timing, JSON) and turns on
`log_lock_waits`. Each phase also saves `pg_stat_lock`, which needs PostgreSQL 19; on an older stack database (`E2E_DB_IMAGE`) it records that the view is unavailable.

`observability/compose.yml` runs Pyroscope (127.0.0.1:4240) and Grafana (127.0.0.1:3240) with the Pyroscope data source.
`run.sh` pushes each phase's profiles to Pyroscope labelled `scenario`, `run` and `scale`. Labels come from the capture
windows, not from k6 baggage, because reading baggage in Marmot would need a new dependency. Profiles are pushed from
the host because a container cannot reach the loopback-only metrics port under rootless Docker.

Read a phase with `go tool pprof -top -cum <file>` and the CSVs sorted by `total_ms` or `seq_tup_read`. Plugins run
as separate processes, so their CPU time is not in Marmot's profiles.
