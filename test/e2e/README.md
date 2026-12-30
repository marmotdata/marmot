# End-to-end suite

A throwaway Marmot built from this checkout, driven through its API, CLI, MCP server and UI, plus one test per
plugin against a real service, an emulator or an HTTP fake. Run it by hand before a release. It is never a PR check.

| Command | What |
|---|---|
| `make e2e` | the release gate (usually run on GitHub Actions, not locally; see below): core journeys, gate suites and every plugin with `"gate": true` in `manifest.json`, then the k6 load smoke |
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
when a download or image pull fails, which the test reports as SKIP-INFRA. Each run sends its events under an
OpenLineage namespace of its own and writes its outputs to a temporary directory, so on a reused stack a run whose
events never arrive finds none of its jobs and fails.

`agents` (gate) takes agents through a running Marmot on models that answer by script. It changes the instance's
default models and where sensitive data may go and puts both back, so no other suite may change them while it runs.

`plugin-tools` (gate) starts two servers of its own on one database, since a pause and the number of admins hold for a
whole Marmot, and kills the one that runs the tools. It then runs a tool in the Docker image, which it builds from this
checkout. Set `E2E_MARMOT_IMAGE` to test an image you already have. It also changes workloads in a k3s of its own through
the kubernetes plugin, with the access that `charts/marmot-kubernetes-tools` gives, so it needs `helm`. It never reads your
kubeconfig. `TestIdentity` has a Grafana of its own trust the keys of a Marmot it starts, and makes every read in chat, over
MCP and from an agent; its containers have no network but each other.

`chat` (gate) takes the Slack app from linking an account to an undone change. It starts a Marmot of its own, because the
way to the fake Slack is in the process's environment. It needs Linux, where a Go program reads `SSL_CERT_FILE`.

The runner's own rules have a fast test that needs no stack: `GOWORK=off go test ./cmd/e2e/`.

## Results

The runner prints a summary and writes `.results/<time>/summary.json` and one log per package. It counts every
top-level test that passed and every place a test went wrong: the test itself, or the subtest that failed or
skipped (a parent that failed only because a subtest failed is reported as that subtest). Each ends as one of:

| Status | Meaning | Fails the gate |
|---|---|---|
| pass | | no |
| fail | an assertion failed, a test or subtest skipped without `SKIP-INFRA:`, a test never finished because its package died (panic, `-timeout`), or the package failed outside any test (`<package>/(package)`: build error, `TestMain` exit) | yes |
| expected-failure | failed, is listed in `expected_failures.json` and every message it printed matches the entry's `match` | no |
| unexpected-pass | listed in `expected_failures.json` but passed; remove the entry | yes |
| flaky | failed, then passed when run once more on its own; add it to `quarantine.json` | yes |
| quarantined | listed in `quarantine.json` (at most 14 days from `added`, capped at 5% of the tests the run ran) | no |
| skip-infra | Docker, an image pull, a container start or the network failed, not Marmot; exit code 3 | exit 3 |
| todo | a manifest plugin with no test directory yet; exit code 3 | exit 3 |

Assertions are never retried. The only retry is the single rerun that tells a flaky test from a failing one; a
test that never finished is not retried.

SKIP-INFRA is only for infrastructure. A fixture container that starts and then exits or never becomes healthy
(a broken WireMock mapping, init script or seed mount), a plugin or SDK that does not build, a Marmot that does not
serve the UI, refuses the login or fails the seed, and a stack whose Marmot does not build or start are failures.
`harness/infra` holds the patterns that mark Docker, registry and network output as infrastructure.

### expected_failures.json

```json
{"id": "EXAMPLE-001", "test": "plugins/trino/TestTrinoViewTransforms", "summary": "one-line neutral summary",
 "evidence": "where the evidence lives", "match": "(?s)column lineage .* differs"}
```

Every field is required. `test` names a top-level test or a subtest (`core/TestX/case`); an entry covers its
subtests, and the closest entry wins. `match` is a Go regular expression that must match **every** message the
failing test printed (each `file.go:N:` message with its continuation lines; the whole output when there is none),
so an entry parks the failure it was written for and nothing else: a second, different failure in the same test
fails the gate. Build `match` from the recorded failure output. An entry whose test passes is an unexpected pass, and
an entry naming a test that did not run in a package that did run fails the gate until it is fixed or removed.

### quarantine.json

```json
{"test": "plugins/x/TestX", "reason": "why it is flaky", "added": "2026-12-08", "expires": "2026-12-22"}
```

`added` and `expires` are `YYYY-MM-DD`, and `expires` is at most 14 days after `added`; anything else stops the
runner before it starts. An expired entry fails the gate. The 5% cap counts the entries for packages the run ran.

## Targets

Tests read only the env file named by `MARMOT_E2E_TARGET` (default `stack/.stack/env`, written by
`stack/stack.sh up`): `MARMOT_URL`, `MARMOT_AUTH` (`apikey`, `password` or `bearer`) and the matching credentials.
Point it at another env file to run the same tests against another instance.

`MARMOT_E2E_HOME_HEADING` sets the level-one heading the UI journeys expect on the home page after sign-in, as a
JavaScript regular expression written without quotes. Leave it unset for the default, `^(Home$|Good (morning|afternoon|evening))`; set
it when the instance under test shows a different home page. Some tools read the env file through a shell, so keep
the pattern free of characters the shell treats specially, such as `(`, `|` and spaces; use `.` or `\s` instead.

## A model for tests

`fakes/model` is a server that speaks the OpenAI chat completions protocol, streamed or not, for tests of anything in
Marmot that asks a model. `model.Start(t)` runs one until the test ends, `Model(name)` names a model on it, and
`Script` says what that model answers, one step for each request. Connect it with `POST /api/v1/models`, with the
server's `URL` as `base_url`. `Sent` returns every request, so a test can check what the model was told and which tools it
was offered. A request past the end of a script, or for a model nobody named, fails the test. Give each test models of its
own name and pin them where Marmot allows it. Its own tests need no stack: `GOWORK=off go test -tags e2e ./fakes/model/`.

## A Slack for tests

`fakes/slack` is a Slack workspace. `slack.Start(t, channels)` runs one until the test ends, and a Marmot started with its
`Env` takes it for slack.com: it is an HTTPS proxy that answers for Slack's hosts itself and passes nothing on. A request
to any other host, or for a method it does not have, fails the test, and so does an acknowledgement that comes too late for
Slack. It refuses unknown channels and block types as Slack does, and tells Marmot of its own direct messages. `Write`,
`Type` and `Press` are what a person does, and `Shown` and `Told` are what they see. Its own tests need no stack:
`GOWORK=off go test -tags e2e ./fakes/slack/`.

## Adding a plugin test

One directory, `plugins/<name>/`, plus its entry in `manifest.json`. No shared code changes.

- `compose.yml`: the services the plugin reads, each image pinned by digest, with a `mem_limit` and a health check.
  Publish ports as `127.0.0.1::<port>` and read them with `Fixture.Port`. The compose project is
  `harness.ProjectName(<name>)`, which adds `E2E_STACK_NAME`, so two stacks never share a fixture.
- `fixture/`: what the test seeds, plus `remove.sql` (or equivalent) for the removal step and `break.*` for the
  proof that the test can fail.
- `expected.json`: what one run over the fixture must leave in Marmot. Write it from the fixture and a trace of
  the plugin's source **before the first run**, and list the trace in its `trace` field. Never copy it from output.
- `<name>_test.go`: seed, run the plugin as a pipeline run through Marmot, assert with `harness.AssertRunAssets`
  and `harness.AssertCatalog`, run again and assert `harness.AssertIdempotentRun`, remove one object and assert what
  the docs say happens, and apply the break step when `harness.Breaking()` is set.

What `expected.json` holds for each asset, and how it is compared:

| Field | Compared |
|---|---|
| `mrn`, `type`, `name`, `providers`, `description`, `tags` | exactly |
| `metadata` | key for key; an extra key fails |
| `volatile_metadata` | an object of key to kind (`string`, `nonempty`, `number`, `integer`, `boolean`, `object`, `array`, `timestamp`): the key must be present with a value of that kind, and is not otherwise compared. A dotted key reaches into nested objects. A list of keys is refused. A scan time is not volatile: a `created` that is the time of the run is a plugin bug to record, not to hide |
| `size_bytes` | the size the plugin measured, exactly, or `"positive"` where the fixture cannot fix it; once one asset in the file has it, an asset without it must have none |
| `columns` | `schema.columns`, exactly and in order |
| `schema` | every other schema key, exactly (the stored JSON string is decoded first) |
| `volatile_schema` | schema keys that must be present with a value of the declared kind |

Any non-empty schema key that `columns`, `schema` and `volatile_schema` do not declare fails, `columns` included
when it is absent. `lineage` lists every edge that touches an expected asset, including edges to stubs or assets
outside the expectation; any other edge touching an expected asset fails, and the run's lineage entities must be
exactly these edges. An edge the plugin sends to an asset nothing catalogues is recorded by every run as a waiting
lineage entity: list each one under `unresolved_lineage` (`source`, `target`, `type`), traced from the fixture and the
plugin source like `lineage`. The run checks require the waiting lineage entities to be exactly that list, so a
misspelt MRN cannot fail unnoticed on every run. `AssertIdempotentRun(t, c, first, again, want)` requires the second run to report no asset
created, updated or deleted and no lineage created, every run entity `unchanged` apart from the declared
`unresolved_lineage` edges, which wait the same way on every run, and the same entities as the first run.

Use a unique zone per run (`harness.UniqueName`) so runs against a reused stack never collide.
`plugins/postgresql` is the worked example.

A failing test is fixed in Marmot or recorded in `expected_failures.json` with an id, a one-line summary, where the
evidence lives and a `match` for its failure. Never loosen an assertion or edit an expectation to match output
without recording why.

## CI

`.github/workflows/e2e.yaml` runs the same suite on GitHub's hosted runners, never on pull requests:

| Trigger | What runs |
|---|---|
| Actions → E2E → Run workflow | `mode` gate or periodic, optional `groups` or `plugin`, load smoke on or off |
| Weekly (Monday 04:00 UTC) | periodic: every plugin, every suite, core journeys, load smoke |
| Release tag `v*` (`release.yaml`) | gate plus load smoke; publishing waits for it |
| Plugin tag `plugins/<name>/v*` (`release-plugin.yaml`) | that plugin's tests; publishing waits for them |

Each run shards into one job for the core journeys and suites and one per plugin group, uploads `.results` per shard and writes each summary to the run page. The `E2E gate` job is the single status the release workflows depend on. Setting the repository variable `E2E_GATE_OVERRIDE` to `true` lets a release publish despite a failed gate; use it only in an emergency and set it back. Pulls are authenticated when the `DOCKERHUB_USERNAME` and `DOCKERHUB_TOKEN` secrets exist.
