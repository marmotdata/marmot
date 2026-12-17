---
name: run-e2e-gate
description: Use when running the Marmot end-to-end suite (make e2e, make e2e-plugins), reading its results or triaging a failing or flaky test, in test/e2e or in Go unit tests. Covers statuses, expected failures, quarantine and what never to do to make a test pass.
---

# Run the E2E gate and triage failures

The suite, its statuses and its JSON formats are defined in `test/e2e/README.md`; read it before changing
`expected_failures.json` or `quarantine.json`. The suite never runs in `make verify` or on PRs (D-4).

## Run

Locally, run only the suites your change touches: one plugin, one group or the core suite. Do not run `make e2e` or
every plugin locally unless nothing else can show the problem; the full gate runs on GitHub Actions (Actions → E2E),
sharded by group, and pulls dozens of fixture images (tens of GB) (R-TEST-5).

| Goal | Command |
|---|---|
| Release gate: core journeys, gate suites, gate plugins, load smoke (prefer Actions → E2E) | `make e2e` |
| One plugin or group | `make e2e-plugins PLUGIN=<name>` or `GROUP=<group>`; set `E2E_STACK_NAME=<unique>` when another stack may be running on the machine |
| Iterate on one test | `make e2e-stack-up`, then in `test/e2e`: `GOWORK=off go test -tags e2e ./plugins/<name>/ -run <Test>`; `make e2e-stack-down` when done |
| The runner's own tests | in `test/e2e`: `GOWORK=off go test ./cmd/e2e/` |

Needs Docker. Browser journeys need a one-time `cd test/e2e/ui && pnpm install && pnpm exec playwright install chromium`.
`make e2e-stack-up` without `down` resets the stack's database, so keys and seeded users change.

## Read the result

The runner prints a summary and writes `test/e2e/.results/<time>/summary.json` plus one log per package.
Exit 0 is a pass; exit 3 means only infrastructure (`skip-infra`) or `todo` stopped it; anything else failed.

## Triage, in this order

1. **skip-infra**: Docker, a pull or the network failed. Rerun. A fixture that starts and then dies, a plugin
   that does not build or a Marmot that does not start is a failure, not infrastructure.
2. **fail**: read the package log. Reproduce on a running stack with `go test -run`. Decide whether Marmot, the
   plugin or the test is wrong, using the plugin source and the fixture, never the observed output (R-TEST-1).
   - Marmot or plugin bug: fix it, with a unit test where possible.
   - Bug that cannot be fixed in this change: add an `expected_failures.json` entry with an id, a neutral
     one-line summary, where the evidence lives and a `match` built from the recorded failure messages that
     matches every message the test printed (R-TEST-4).
   - The test or `expected.json` is wrong: fix it from the fixture and source trace, and add the reason to the
     `trace` field (R-TEST-3). A journey that depends on other data on the stack (row order, a top-N list, the
     size of the user list) is a test bug: scope it to the data it created.
3. **flaky** (failed, then passed on the runner's single rerun): find the cause first; shared state, ordering,
   time and ports are the usual ones. If it cannot be fixed now, add a `quarantine.json` entry with a reason,
   `added` today and `expires` at most 14 days later. The cap is 5% of the tests run.
4. **unexpected-pass**: remove the `expected_failures.json` entry.

## Flaky Go unit tests

Reproduce with `GOWORK=off go test -run '^TestName$' -count=50 -race ./internal/<pkg>/`. Fix the cause (a shared
database without `pgtest.TempDB`, map ordering, wall-clock time, goroutine leaks). Never add retries, sleeps or
`t.Skip` to make it pass.

## Never

- Weaken, skip or delete an assertion, or edit an expectation to match output (R-TEST-1).
- Retry assertions in test code (R-TEST-4).
- Prune Docker resources or kill processes you did not start (R-PROC-3).
- Edit `expected_failures.json`, `quarantine.json` or `manifest.json` beyond your own entries (R-PROC-1).
