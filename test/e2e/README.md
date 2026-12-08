# End-to-end suite

A throwaway Marmot built from this checkout, driven through its API, CLI, MCP server and UI, plus one test per
plugin against a real service, an emulator or an HTTP fake. Run it by hand before a release. It is never a PR check.

| Command | What |
|---|---|
| `make e2e` | the release gate: core journeys and every plugin with `"gate": true` in `manifest.json` |
| `make e2e-plugins GROUP=rdbms` | every plugin in a group, gate or not |
| `make e2e-plugins PLUGIN=postgresql` | one plugin (comma-separate several) |
| `make e2e-stack-up` / `make e2e-stack-down` | leave a stack running to iterate with `go test -tags e2e ./plugins/<name>/` |

The stack builds the UI (`make frontend-build`) when `web/marmot` changed since the last build and compiles
Marmot with `-tags production` so it serves the pages. The browser journeys need a one-time
`cd test/e2e/ui && pnpm install && pnpm exec playwright install chromium`; without it they report SKIP-INFRA.

The suite is its own Go module behind the `e2e` build tag, so `make verify` never runs it. Run Go commands here
with `GOWORK=off`.

## Suites

Tests that are not about one plugin live in `suites/<name>/` with an entry under `suites` in `manifest.json`
(`group`, `gate`, `mem_mb`, `images`, `needs_plugins`). The runner picks them like plugins: `make e2e` runs the gate
suites, `-mode periodic` runs all of them and `-suite a,b` runs only those (and no plugins, as `-plugin` alone runs no
suites). It builds each selected suite's `needs_plugins` into the stack, schedules suites in the same memory-budgeted
waves and reports them as `suites/<name>/<Test>`. `openlineage` (gate) and `openlineage-spark` (periodic, a 1.3 GB
image) run real OpenLineage producers against Marmot; `make openlineage-it` runs both. A producer's `run.sh` exits 75
when a download or image pull fails, which the test reports as SKIP-INFRA.

## Results

The runner prints a summary and writes `.results/<time>/summary.json` and one log per package. Every test ends as
one of:

| Status | Meaning | Fails the gate |
|---|---|---|
| pass | | no |
| fail | an assertion failed, or a test skipped without `SKIP-INFRA:` | yes |
| expected-failure | failed and is listed in `expected_failures.json` | no |
| unexpected-pass | listed in `expected_failures.json` but passed; remove the entry | yes |
| flaky | failed, then passed when run once more on its own; add it to `quarantine.json` | yes |
| quarantined | listed in `quarantine.json` (expires after 14 days, capped at 5% of tests) | no |
| skip-infra | a container or image failed, not Marmot; exit code 3 | exit 3 |
| todo | a manifest plugin with no test directory yet; exit code 3 | exit 3 |

Assertions are never retried. The only retry is the single rerun that tells a flaky test from a failing one.

## Targets

Tests read only the env file named by `MARMOT_E2E_TARGET` (default `stack/.stack/env`, written by
`stack/stack.sh up`): `MARMOT_URL`, `MARMOT_AUTH` (`apikey`, `password` or `bearer`) and the matching credentials.
Point it at another env file to run the same tests against another instance.

## Adding a plugin test

One directory, `plugins/<name>/`, plus its entry in `manifest.json`. No shared code changes.

- `compose.yml`: the services the plugin reads, each image pinned by digest, with a `mem_limit` and a health check.
  Publish ports as `127.0.0.1::<port>` and read them with `Fixture.Port`.
- `fixture/`: what the test seeds, plus `remove.sql` (or equivalent) for the removal step and `break.*` for the
  proof that the test can fail.
- `expected.json`: what one run over the fixture must leave in Marmot. Write it from the fixture and a trace of
  the plugin's source **before the first run**, and list the trace in its `trace` field. Never copy it from output.
- `<name>_test.go`: seed, run the plugin as a pipeline run through Marmot, assert with `harness.AssertRunAssets`
  and `harness.AssertCatalog`, run again and assert nothing changed, remove one object and assert what the docs
  say happens, and apply the break step when `harness.Breaking()` is set.

Use a unique zone per run (`harness.UniqueName`) so runs against a reused stack never collide.
`plugins/postgresql` is the worked example.

A failing test is fixed in Marmot or recorded in `expected_failures.json` with an id, a one-line summary and
where the evidence lives. Never loosen an assertion or edit an expectation to match output without recording why.
