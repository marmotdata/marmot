# Marmot rules

Every change follows these. [AGENTS.md](AGENTS.md) is the short guide. Cite rules by id in reviews, commit
bodies, lint configs and test names. Ids are never reused: a retired rule keeps its row with "Retired" in
"Checked by". "Checked by" names the command that fails when the rule is broken; "review" means only a
reviewer catches it. `make verify-rule-ids` checks that every id cited in the repository exists here.

## Go

| ID | Rule | Why | Checked by |
|---|---|---|---|
| R-GO-1 | Go comments are one long line in British English, with no Oxford comma and no em dash | The codebase reads as one voice, and wrapped comments churn diffs | review |
| R-GO-2 | Asset types are plain strings sent as they are (`type: "agent"`), never pre-registered in a shared enum or registry; a private constant inside one plugin is fine | Types are dynamic and any producer may add one | review |
| R-GO-3 | Every Go module (root, `plugins/*`, `sdk/go`) declares the root `go.mod`'s `go` version | Release builds use one toolchain for all of them | review |
| R-GO-4 | A goroutine under `internal/` ends its own panics: begin it with `defer fault.Caught(…)`, or a loop's rounds with `fault.Try(…)`; one that can't break says why on the line above with `// Unguarded: …` | A panic in any goroutine ends the whole server and every request in it | `make verify-go` (`go test ./internal/fault`) |

## Plugins

| ID | Rule | Why | Checked by |
|---|---|---|---|
| R-PLUGIN-1 | Config fields take a `group:"…"` tag (Authentication, Discovery, Advanced, AI enrichment, or a group the plugin already uses); untagged fields are connection essentials | The UI lays out the form from these tags, essentials first | review |
| R-PLUGIN-2 | `default` struct tags only document a default, so `Validate()` sets every default explicitly | Nothing reads the tag at runtime | review |
| R-PLUGIN-3 | A bool field that defaults to true checks whether its key is present in `rawConfig` before applying the default | Go's zero value cannot tell "unset" from `false` | review |
| R-PLUGIN-4 | Each plugin is built, vetted and tested on its own with `GOWORK=off` | Plugins pin different `plugin-sdk` versions and CI has no `go.work` | `make verify-plugin P=<name>` |
| R-PLUGIN-5 | `Meta()` sets `MarmotVersion` to a lower bound such as `">=0.13.0"` | The plugin index offers each version only to Marmots that can run it | CI `test-plugins.yaml` |
| R-PLUGIN-6 | A config field that may hold a credential carries `sensitive:"true"`, maps of settings included | Sensitive values are stored encrypted and shown masked | review |
| R-PLUGIN-7 | A plugin reads only what its config points at: no `$ref`, include or URL outside the source it was given | Pipeline config is user input, and following its references reaches other systems | review |
| R-PLUGIN-8 | A read that fails for one object (a schema, columns, stats) fails the run; it never sends the object with those fields empty | An empty field replaces what the catalog holds, so one denied read wipes good metadata on the next run, and a skipped object may read as removed | review |
| R-PLUGIN-9 | A statement Marmot writes for PostgreSQL or a relative names the schema of every function (`pg_catalog.count(*)`), and the postgresql and timescale plugins read the catalog through `readCatalog`; people's own statements stay as written | Names without a schema depend on the search path and on what its schemas hold, operators included | `make verify-plugin P=<name>` (`go test ./internal/plugin/install`) |

## API, MCP and database

| ID | Rule | Why | Checked by |
|---|---|---|---|
| R-API-1 | New integrations send lineage through `/lineage/direct` and `/lineage/batch`, not OpenLineage `RunEvent`s | The direct endpoints are simpler and carry Marmot's own model | review |
| R-API-2 | A change to a handler, its annotations or a type it returns regenerates `docs/` with `make swagger` in the same commit | `docs/` feeds the SDKs | `make verify-swagger` |
| R-API-3 | Every route has `common.WithAuth` and a `common.RequirePermission` for each resource it reads or changes; a public route says why in a comment | Middleware is the only access check | review |
| R-API-4 | Error responses, run events and logs shown to users never carry database errors, connection strings or secret values | They leak schema, hosts and credentials | review |
| R-MCP-1 | MCP tools render catalog text through the helpers in `internal/mcp/render.go` (`named`, `quoted`, `fenced`), never raw | Text anyone wrote into the catalog must not read as the server's own instructions | review, `internal/mcp` tests |
| R-DB-1 | Migrations are additive: the previous release must still run against the new schema; drop or rename only in a later release | Rollbacks and rolling upgrades start the old binary on the new schema | review |
| R-DB-2 | A migration is a new `internal/store/postgres/migrations/NNNNNN_<name>.sql` with a down section; a released migration is never edited | Databases that already ran it never see the edit | review |
| R-DB-3 | Index builds on existing tables use `CONCURRENTLY` under `---- tern: disable-tx ----` | A plain build locks writes for its whole run | review |

## Console

| ID | Rule | Why | Checked by |
|---|---|---|---|
| R-UI-1 | User-facing text is a Paraglide message (`m.key()`), never a literal in a `.svelte` or `.ts` file | Every string must be translatable | `make verify-web` (`marmot/no-untranslated-strings`) |
| R-UI-2 | New strings go in `web/marmot/messages/en.json`; change another catalogue only when someone can review that language | Paraglide falls back to English, and a translation nobody can check is worse than the fallback | `make verify-web` (`i18n:check`, English only), review |
| R-UI-3 | Navigation and pages are shown to everyone, with a plain no-access state where the viewer lacks permission; raw permission names never appear | Hidden features look missing, and permission ids mean nothing to users | review, `test/e2e` UI journeys |
| R-UI-4 | Creating uses a modal for small creates, a Blade when starting from a list, a sectioned page for complex objects and a wizard only for pipelines; view pages edit inline | One predictable pattern per size of task | review |
| R-UI-5 | UI copy follows the design system's copy guide: errors say what failed, why if known and what to do next; empty states say what is missing and how to add it; no sentences that summarise live data, except short ones about one place of the land on Home whose every number the server counted and which leave out what it doesn't know; numerals for counts; no badge for the default happy state | The app cannot count, pluralise and translate every combination, and such copy goes stale | review |

## Component library and tokens

Applies to `web/marmot` and the docs site under `web/docs/src`. The published library is the `@marmotdata/*`
packages on npm (`svelte`, `elements`, `css`, `tokens`, `icons`, `react`).

| ID | Rule | Why | Checked by |
|---|---|---|---|
| R-DS-1 | Use the library's components; never re-implement a button, input, select, dialog, table or card | One look and one accessibility story | `make verify-web` (ESLint, warning; existing cases in `web/marmot/eslint-suppressions.json`, which may only shrink) |
| R-DS-2 | Colour, spacing, radius, shadow and font values come from library tokens or classes: no raw hex or rgb, no arbitrary Tailwind values (`p-[13px]`), no inline styles | Raw values drift from the theme and break light and dark modes | `make verify-web` (`marmot/design-raw-length`, `marmot/design-inline-colour`, better-tailwindcss arbitrary values; baseline in `eslint-suppressions.json`) |
| R-DS-3 | Icons use the library's icon names | Unknown names render blank | `make verify-web` (`marmot/design-icon-names`) |
| R-DS-4 | A view has at most one primary action | The primary style marks the one thing to do next | `make verify-web` (`marmot/design-one-primary`, warning) |
| R-DS-5 | A section reuses the page's heading, card and panel treatment: no two-tone headings, overlapping panels or numbered cards used nowhere else | One-off visuals read as a different product | review |

## Writing

Applies to UI strings in `web/marmot/messages/en.json`, user docs in `web/docs` and plugin READMEs, except where a rule names its scope. UI copy also follows the copy guide of the published design system (design.marmotdata.io); where it and a docs rule disagree, the design system wins for the console and these rules win for docs.

| ID | Rule | Why | Checked by |
|---|---|---|---|
| R-WRITE-1 | A heading is one phrase: no full stop and never two sentences | "Ask once. Get answers." is a slogan, not a heading | `make verify-prose` (Vale `Marmot.R-WRITE-1`, error) |
| R-WRITE-2 | Body text is full sentences, not clipped fragments | Fragments read as marketing and lose meaning | `make verify-prose` (Vale `Marmot.R-WRITE-2`, warning) |
| R-WRITE-3 | No staccato pairs of short sentences ("Two services. Not seven.") | Same | `make verify-prose` (Vale `Marmot.R-WRITE-3`, warning) |
| R-WRITE-4 | No negation lists ("No X, no Y, no Z") | Say what the thing does | `make verify-prose` (Vale `Marmot.R-WRITE-4`, error) |
| R-WRITE-5 | No "X, not Y" or slogan titles; a title names the thing or the task ("Every number has a receipt" fails) | Readers scan titles to find things | `make verify-prose` (Vale `Marmot.R-WRITE-5`, warning), review |
| R-WRITE-6 | No em dash | House style | `make verify-prose` (Vale `Marmot.R-WRITE-6`, error) |
| R-WRITE-7 | No Oxford comma | House style | `make verify-prose` (Vale `Marmot.R-WRITE-7`, warning) |
| R-WRITE-8 | British English spelling; product terms as listed in the prose linter's vocabulary | One voice | `make verify-prose` (Vale `Marmot.R-WRITE-8`, warning) |
| R-WRITE-9 | UI strings say "catalog", not "catalogue" | One product word in the console | `make verify-prose` (Vale `Marmot.R-WRITE-9`, error, `en.json` only) |
| R-WRITE-10 | Docs and READMEs leave out filler and hype words: simply, just, easy, straightforward, obviously, merely, please, powerful, robust, unlock | They add nothing, and they cost trust when the task is not easy for the reader | `make verify-prose` (Vale `Marmot.R-WRITE-10`, error) |
| R-WRITE-11 | A docs page opens with what the thing does or what the page gets done, never by describing itself ("This guide walks you through", "In this page", "By the end of this page", "Let's") | Readers arrive from search and need the point first | `make verify-prose` (Vale `Marmot.R-WRITE-11`, error) |
| R-WRITE-12 | Docs refer to things by name or by link, never by position ("see above", "the table below", "the former"); describing a screen layout ("on the left") is fine | People scan, and agents read one section at a time | `make verify-prose` (Vale `Marmot.R-WRITE-12`, error) |
| R-WRITE-13 | Docs describe what the product does today: no "currently", "coming soon" or "will be added" | Such words date the page, and a planned feature reads as a promise | `make verify-prose` (Vale `Marmot.R-WRITE-13`, error) |
| R-WRITE-14 | Headings, titles and sidebar labels are in sentence case | Title Case reads as marketing and is applied inconsistently | `make verify-prose` (Vale `Marmot.R-WRITE-14`, warning), review |
| R-WRITE-15 | No exclamation marks in docs or UI strings | The voice stays calm | `make verify-prose` (Vale `Marmot.R-WRITE-15`, error) |
| R-WRITE-16 | Use the plain, common word: "select" not "click", "manually" not "by hand", "remove" not "get rid of", "you can" not "allows you to" | Plain words read faster for every reader | `make verify-prose` (Vale `Marmot.R-WRITE-16`, error) |
| R-WRITE-17 | One name per thing, named by how it works: the "default role" is what a new member is given when no mapping applies, and a later grant or mapping replaces it; a "base role" is one everyone keeps and grants add to; never "baseline role" | Two names for one thing read as two things, and the wrong one misstates how access works | `make verify-prose` (Vale `Marmot.R-WRITE-17`, error, "baseline role" only), review |
| R-WRITE-18 | Docs sentences stay under about 25 words and paragraphs under about five sentences | Long sentences are skimmed and misread | `make verify-prose` (Vale `Marmot.R-WRITE-18`, warning, over 30 words), review |
| R-WRITE-19 | Examples use realistic names (`warehouse`, `orders_daily`, `marmot.example.com`) and IP addresses from the documentation ranges (192.0.2.0/24, 198.51.100.0/24), never foo, Acme or lorem ipsum | Realistic examples show how the thing is really used | `make verify-prose` (Vale `Marmot.R-WRITE-19`, warning, prose only), review |
| R-WRITE-20 | A button or label is a verb and an object ("Run query") with no leading or trailing arrow; a destructive action names what it destroys ("Delete data product") | A label says what will happen | `make verify-prose` (Vale `Marmot.R-WRITE-20`, error, `en.json` only), review |
| R-WRITE-21 | Docs talk to the reader as "you" and give steps in the imperative; "we" only when the team recommends or admits something, never "I" | One voice across every page | `make verify-prose` (Vale `Marmot.R-WRITE-21`, warning) |
| R-WRITE-22 | No en dash or spaced hyphen used as a dash; a page title's " - Marmot" suffix is a separator | Same as R-WRITE-6 | `make verify-prose` (Vale `Marmot.R-WRITE-22`, warning) |
| R-WRITE-23 | Use the short form of a wordy phrase: "to" not "in order to", "can" not "is able to", "before" not "prior to", "some" not "a number of" | Every extra word is one more the reader skims past | `make verify-prose` (Vale `Marmot.R-WRITE-23`, error) |
| R-WRITE-24 | Docs name people and work plainly, with no project jargon: never pilot, stakeholder, champion, adoption, journey, leverage, empower, buy-in, quick win or best practice | Jargon is longer than the plain words and reads as consultancy | `make verify-prose` (Vale `Marmot.R-WRITE-24`, error) |
| R-WRITE-25 | A docs page ends with "Next steps", never a section that repeats it ("Summary", "Conclusion", "What you built") | The reader has just read it | `make verify-prose` (Vale `Marmot.R-WRITE-25`, error) |
| R-WRITE-26 | No hedges, intensifiers or announcing phrases: very, really, actually, basically, essentially, quite, of course, in other words, "note that", "keep in mind that", "it's worth noting that" | They weaken the sentence and add no fact; if something matters, say it | `make verify-prose` (Vale `Marmot.R-WRITE-26`, error) |
| R-WRITE-27 | Say what the product does in the present tense: "Marmot sends", not "Marmot will send" | The product already does it; the future tense reads as a promise | `make verify-prose` (Vale `Marmot.R-WRITE-27`, warning) |
| R-WRITE-28 | An example names a widely used tool (Postgres, Snowflake, GitHub, Slack, Kubernetes) or stays generic ("when a deployment fails"); a niche tool is named only on the page about it or where the product's own behaviour depends on it | Readers who do not use a niche tool stop at its name and miss the point of the example | review |

## Docs

| ID | Rule | Why | Checked by |
|---|---|---|---|
| R-DOC-1 | User docs go in `web/docs/docs`; root `docs/` holds only generated swagger | Hand-written files in `docs/` are overwritten | `make verify-swagger` |
| R-DOC-2 | A plugin's docs are `plugins/<name>/README.md`, updated in the same change as the plugin | The README is published with each plugin release | review |
| R-DOC-3 | A change to behaviour, config or the API updates its page in `web/docs/docs` in the same change; never edit `web/docs/versioned_docs` | Released docs are snapshots | review |
| R-DOC-4 | Each docs page is one type: a concept (noun title: how it works, limitations), a how-to (imperative title: one task), a reference (complete neutral tables) or a tutorial (one guided path); a feature that needs both understanding and setup gets a concept page and a how-to that link to each other | A page mixing types serves no reader well | review |
| R-DOC-5 | A how-to lists prerequisites as states the reader can check, takes numbered steps with one action each, then ends with a step that checks it worked, a troubleshooting table quoting errors exactly and "Next steps"; follow `.agents/skills/write-docs/SKILL.md` | Readers need to know they succeeded and how to recover | review |
| R-DOC-6 | The first path on a page is the one with the fewest prerequisites, usually the UI; the CLI, Terraform and the API are alternatives in a `<Tabs groupId="method" queryString>` switcher ordered UI, CLI, Terraform, never a step everyone must take | Readers should not be pushed into a tool they did not choose | review |
| R-DOC-7 | `<TipBox>` is only for data loss or security (`variant="warning"` or `"danger"`), at most one per section; cards only on landing pages; no essential content in collapsibles | Readers skip coloured boxes, and agents and scanners miss collapsed content | `make verify-prose` (`scripts/check-docs.sh`; existing cases listed there, which may only shrink), review |
| R-DOC-8 | A UI task shows its screen with `<ThemedImg>` as a light and dark pair, cropped to what the steps touch, at most one per section; never a picture of code, config or output | A screenshot lets readers match the screen to the steps | review |
| R-DOC-9 | A code block names its language, follows a sentence ending in a colon, has no `$` prompt and no output mixed in; secrets come from the environment (`${PG_PASSWORD}`) and placeholders are `<lower-kebab-case>` | Readers and agents copy code exactly as written | `make verify-prose` (`scripts/check-docs.sh`, prompts), review |
| R-DOC-10 | A new page is added to `web/docs/sidebars.ts`; a page that moves or is removed keeps its old URL working with a `slug` or a redirect | The sidebar is written by hand, and file paths are URLs people link to | review |
| R-DOC-11 | Docs name only what the product offers today, state a limitation where a reader would otherwise get stuck along with what to do instead, and carry no marketing | Anything else misleads, and what is not written down does not exist for an agent | review |
| R-DOC-12 | A plugin README holds only what the plugin's metadata cannot: a short intro saying what it catalogues and what lineage it draws, supported versions, required permissions and vendor-side setup, non-obvious naming or cross-plugin links, and limits a user would otherwise hit; config fields, asset types and fields, tools, triggers, sign-in methods and preview are documented in the metadata itself, so every config field, asset field, tool, parameter and trigger has a description that stands alone | The registry and the console render the metadata, so a README that repeats it drifts out of step and buries the setup steps readers need | `make verify-prose` (`scripts/check-docs.sh`: no Tools, Triggers, Configuration or preview sections and no field, tool, asset or MRN tables in plugin READMEs), review |

## Tests

| ID | Rule | Why | Checked by |
|---|---|---|---|
| R-TEST-1 | Never delete, skip or weaken an assertion, or change an expected value to match observed output; fix the code or record an expected failure with a reason | Tests are the only verifier a change has | review |
| R-TEST-2 | `make verify` passes, with `MARMOT_TEST_POSTGRES_DSN` set, before work is handed back | Database tests skip silently without it | `make verify` |
| R-TEST-3 | An E2E `expected.json` is written from the fixture and a trace of the plugin source before the first run, with the trace in its `trace` field | Copying output only proves the plugin agrees with itself | review |
| R-TEST-4 | A flaky E2E test goes in `test/e2e/quarantine.json` with a reason and at most 14 days; a known failure goes in `expected_failures.json` with a `match`; no retries in test code | Retries hide real failures | E2E runner |
| R-TEST-5 | Locally run only the E2E suites a change touches (`make e2e-plugins PLUGIN=<name>`, the core suite); the full gate and the all-plugin matrix run on GitHub Actions | The full run pulls dozens of fixture images, tens of GB, and takes minutes the sharded CI run does better | review |

## Agent files and process

| ID | Rule | Why | Checked by |
|---|---|---|---|
| R-AGENT-1 | Agent-maintained files (`AGENTS.md`, `CLAUDE.md`, `RULES.md`, `.agents/`, PR template) hold only repo-wide, public, non-personal content: no home paths, emails, account names, credentials or internal hosts, no machine, shell or editor setup and nothing about other repositories | The repository is public and serves every contributor | `make verify-agent-files`, review |
| R-AGENT-2 | Personal or machine-specific guidance goes in `CLAUDE.local.md`, `.claude/` (settings, permissions, local links) or user-level memory, never a tracked file | Same | `make verify-agent-files`, review |
| R-AGENT-3 | Skills are `.agents/skills/<name>/SKILL.md` with `name` equal to the directory; `.claude/skills` is never committed; `AGENTS.md` names the skill to read for each task | One copy serves every tool | `make verify-agent-files` |
| R-AGENT-4 | A committed agent definition lists its tools, and a reviewer agent is read-only | Nothing under `.claude/` is committed any more (D-17) | Retired |
| R-AGENT-5 | Root `AGENTS.md` stays under 100 lines and each area `AGENTS.md` under 60 | Agents follow short files better | `make verify-agent-files` |
| R-AGENT-6 | Rule ids are unique and well formed, and every id cited anywhere exists here | A dangling id points nowhere | `make verify-rule-ids` |
| R-PROC-1 | Stage only your own hunks of shared files (`Makefile`, `AGENTS.md`, `RULES.md`, `test/e2e/manifest.json`, `expected_failures.json`); diff before committing | Others may have unfinished edits in the same file | review |
| R-PROC-2 | Commit messages say what changed and why in neutral terms; a security fix never describes how to exploit the old behaviour | History is public as soon as it is pushed | review |
| R-PROC-3 | Never run commands that act on resources you did not create (`docker system prune`, `docker builder prune`, `pkill -f`, `git clean`, `git reset --hard`) | They destroy other people's work and caches | review |
| R-PROC-4 | One logical change per commit, each passing `make verify`; commit only when asked | Each commit can be reviewed and reverted on its own | review |

## Decisions

A decision changes only by a reviewed change to this table.

| ID | Decision |
|---|---|
| D-1 | `AGENTS.md` is the one instruction file for every agent tool; each `CLAUDE.md` is `@AGENTS.md`; no per-tool rule copies |
| D-2 | Skills live in `.agents/skills`; `.claude/skills` is a relative symlink to it |
| D-3 | Rules are traced by grepping their id; there are no per-test trace tags and no mutation gate |
| D-4 | The E2E suite (`test/e2e`) runs by hand and on release tags, never as a PR check |
| D-5 | Every plugin is its own Go module, built with `GOWORK=off`; core plugin versions, digests, gallery summaries and the names of connection settings are pinned in `internal/plugin/install/core_plugins.json` with `tools/plugin-pin`, in a separate `plugin: pin` commit once the release workflow has published the tags, and a plugin change reaches users only after that pin |
| D-6 | Request bodies are capped before handlers run: `server.max_request_body_bytes` (10 MiB) and `server.max_ingest_body_bytes` (256 MiB, run batches), answered with 413; slow bodies time out with 408. A route needing more gets an entry in `bodyLimits` in `internal/cmd/run.go` |
| D-7 | The session signing key is stored encrypted with `server.encryption_key`; a changed or lost key stops startup, `server.encryption_key_file` never makes a new key for a database that holds encrypted secrets, and replicas upgrade together to the first release that encrypts it |
| D-8 | WebSocket connections authenticate like the REST API, recheck the credential while connected and compare `Origin` exactly |
| D-9 | Run responses, run events and CLI ingest output carry no database errors or connection details |
| D-10 | MCP tools return catalog text as quoted data with invisible characters removed, and record agent lineage only for callers allowed to write lineage |
| D-11 | Password sign-in: failures take equal time, usernames match exactly, the first sign-in forces a password change, and rate limits are per caller; a new database gives `admin` no password unless `auth.admin_password` or `auth.admin_password_file` holds one or `auth.setup_link` is false, and a later start takes one from there only while `admin` has none and nobody else is an active administrator, or still has the documented one. Otherwise a one-time code from `marmot setup-link`, kept as a hash for 15 minutes, sets the first one, or, unless `auth.first_visitor_setup` is false, whoever opens Marmot first within 30 minutes of its database being made, by the database's clock and only from a page of Marmot's own, not at a public name over plain HTTP that `server.root_url` doesn't name |
| D-12 | OAuth consent approves only the request it showed, revoking an app ends every grant, SSO sign-in uses PKCE and a nonce; identity-provider tokens count only when issued for Marmot |
| D-13 | Tokens held by connected apps or issued by an identity provider cannot create API keys, passwords, invites or linked sign-ins |
| D-14 | A stored pipeline secret is kept only while the connection settings it was saved with are unchanged. Someone with `tool:manage` may also change the lists of `internal/plugin/toollists.go`, exact paths of core plugins that only say what tools may read or change and never where a secret goes; one that a write goes by takes the secret again while the pipeline has a write switched on |
| D-15 | Asset external links accept only web (`http`, `https`) URLs; uploaded images are size-checked before decoding |
| D-16 | CI pins actions, tools and images by digest and gives each job only the permissions it uses |
| D-17 | Nothing under `.claude/` is committed: Claude Code settings and permissions are each person's own, instructions come from `AGENTS.md` and skills from `.agents/skills` |
| D-18 | Every call to a language model goes through the gate in `internal/core/modelconn`, and every piece of text in it carries its origin; an unlabelled piece counts as sensitive. `TestOnlyTheGateCallsModels` fails on any other call |
