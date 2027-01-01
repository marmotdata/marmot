# Guide for coding agents

How to work on Marmot with any coding agent. It covers only what the repository does not make obvious.
The rules, with ids, are in [RULES.md](RULES.md); if the two disagree, RULES.md wins.

## Before handing work back

`make verify` must pass (R-TEST-2). It needs `MARMOT_TEST_POSTGRES_DSN` pointing at a Postgres whose user can
create databases, because without it the database tests skip. A throwaway one, quick as it never syncs:

```
docker run -d --rm --name marmot-test-pg -e POSTGRES_PASSWORD=postgres -p 55432:5432 postgres:19-alpine -c fsync=off
export MARMOT_TEST_POSTGRES_DSN='postgres://postgres:postgres@localhost:55432/postgres?sslmode=disable'
```

A plugin change also needs `make verify-plugin P=<name>`. `make -k verify` shows every failing check.

## Commands

| Command | What |
|---|---|
| `make verify` | Go build, vet, lint and tests; svelte-check, prettier, ESLint and the message check; swagger drift; agent files; rule ids; prose (Vale over docs, UI strings, READMEs, plugin and CLI text) and docs structure |
| `make verify-plugin P=<name>` | `GOWORK=off` build, vet and test of one plugin; `make verify-plugins` does all of them side by side |
| `make verify-agent-files` / `make verify-rule-ids` | the agent-file and rule-id checks on their own |
| `make dev-deps` | golangci-lint, swag, go-swagger and actionlint at CI's versions |
| `make build` / `make dev` | `bin/marmot`; `dev` adds the swagger UI and runs it |
| `make swagger` | regenerate `docs/` after any API change |
| `make sdk-generate` | regenerate the Go, Python and TypeScript SDKs from `docs/swagger.yaml` |
| `make fix` | prettier `--write` in `web/marmot` |
| `make e2e-plugins PLUGIN=<name>` / `make e2e` | end-to-end suite against a throwaway Marmot; locally run only what you touched, the full gate runs on Actions (R-TEST-5); see [test/e2e/README.md](test/e2e/README.md) |
| `make install-hooks` | opt-in pre-commit hook: gofmt and the agent-file check on staged files |
| `make agent-setup` | Claude Code only: link `.claude/skills` to `.agents/skills` locally (gitignored) |

## Facts that are easy to get wrong

- Each `plugins/<name>/` is its own Go module pinning its own `plugin-sdk`; build with `GOWORK=off`. A local
  `go.work` may leave plugins out, so a workspace build can pass while CI fails.
- The binary serves the UI only when built with `-tags production` after `make frontend-build`; `make build`
  serves the API alone.
- Generated, never edited by hand: `docs/` (swagger), `sdk/go/internal/gen`, `sdk/python/src/marmot/generated`,
  `sdk/ts/src/_gen`, `web/marmot/src/lib/paraglide`.
- Database tests use `pgtest.TempDB(t)`: a fresh database with every migration applied, dropped afterwards.
- `marmot ingest` downloads only the core plugins its config names; the server downloads only those its pipelines
  use, or `plugins.preinstall`. Tests set `MARMOT_PLUGINS_AUTOINSTALL=false`, which never downloads.
- `test/e2e` is its own module behind the `e2e` build tag, so `make verify` never runs it.
- A change under `charts/` needs a `Chart.yaml` version bump; CI checks the increment. `make chart-lint` fails
  in a git worktree, so run `ct lint --all` there; in a new worktree also run `pnpm install` in `web/marmot`.
- Runs carry a finalizer: delete Runs before removing the operator, or their namespaces stay Terminating. The
  chart's default image is the last release, so test unreleased operator code with an image built from the tree.
- Security behaviour contributors must keep (body limits, signing key, WebSocket auth, MCP output, token
  rules) is listed as decisions D-6 to D-16 in RULES.md.

## Rules broken most often

- R-TEST-1: never weaken a test or copy observed output into an expectation.
- R-API-2: an API change regenerates `docs/` with `make swagger` in the same commit.
- R-API-3: every route has `WithAuth` and a `RequirePermission` per resource.
- R-UI-1, R-UI-2: UI text is `m.key()` from `messages/en.json`; leave other catalogues alone.
- R-PLUGIN-2, R-PLUGIN-3: plugin defaults are set in `Validate()`; bool defaults check `rawConfig`.
- R-DOC-2: plugin docs are `plugins/<name>/README.md`, not pages under `web/docs/docs/Plugins`.
- R-DB-1: migrations stay compatible with the previous release.
- R-PROC-1: stage only your own hunks of shared files.

## Area guides

Read the one for the area you change: [plugins/](plugins/AGENTS.md), [web/marmot/](web/marmot/AGENTS.md),
[web/docs/](web/docs/AGENTS.md), [sdk/](sdk/AGENTS.md).

Before starting one of these tasks, read its skill file and follow it:

| When you | Read first |
|---|---|
| add a plugin | `.agents/skills/add-plugin/SKILL.md` |
| add or change an API endpoint | `.agents/skills/add-api-endpoint/SKILL.md` |
| change the database schema | `.agents/skills/add-migration/SKILL.md` |
| run, read or triage the end-to-end suite | `.agents/skills/run-e2e-gate/SKILL.md` |
| write or restructure a docs page | `.agents/skills/write-docs/SKILL.md` |

To review a change, check it against the rules in RULES.md for the areas it touches.

## Where a lesson goes

When you learn something worth keeping, put it in the right place (R-AGENT-1, R-AGENT-2):

| The lesson is | It goes in |
|---|---|
| true for every contributor and every tool | `RULES.md` (a rule with a check), the area `AGENTS.md` (a fact) or the skill it concerns |
| about one person, machine, shell, editor or workflow | that person's `CLAUDE.local.md`, `.claude/settings.local.json` or user memory, never a tracked file |
| about anything outside this repository | nowhere in this repository |

A new rule gets the next free id in its section and a "Checked by" entry; ids are never reused (R-AGENT-6).

## Commits

- Commit only when asked; one logical change per commit, each passing `make verify` (R-PROC-4).
- Before committing a shared file (`Makefile`, `AGENTS.md`, `RULES.md`, `test/e2e/manifest.json`,
  `expected_failures.json`), diff it and stage only your own hunks (R-PROC-1).
- Messages are `area: what changed`, in neutral terms; a security fix never explains an exploit (R-PROC-2).
- Never run commands that act on resources you did not create, such as Docker prune or `pkill -f` (R-PROC-3).
