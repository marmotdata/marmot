---
name: add-plugin
description: Use when adding a new Marmot plugin under plugins/<name>, including its README and its end-to-end test directory under test/e2e/plugins/<name>. Covers module setup, config tags, Meta, unit tests, docs and the E2E fixture and expected.json.
---

# Add a plugin

`plugins/postgresql` and `test/e2e/plugins/postgresql` are the worked example. Read them first, then
`web/docs/docs/Develop/plugin-sdk-reference.md` (Source interface, MRNs, column schema) and `plugins/AGENTS.md`.

## 1. Module

1. Create `plugins/<name>/` with `go.mod` (`module github.com/marmotdata/marmot/plugins/<name>`), `main.go`,
   `Makefile`, `.goreleaser.yaml` and `<name>/` holding `source.go`, `metadata.go` and tests. Copy the shape of
   `plugins/postgresql`; its `.goreleaser.yaml` with the name changed is what the release workflow builds from.
2. `go.mod` declares the root `go.mod`'s `go` version (R-GO-3) and the same `plugin-sdk` version as a recently
   changed plugin. Run `GOWORK=off go mod tidy` in the plugin directory.
3. `main.go` only calls `pluginsdk.Serve(&pluginsdk.ServeConfig{Meta: <name>.Meta(), Source: &<name>.Source{}})`.
4. `Meta()` sets `MarmotVersion` to a lower bound such as `">=0.13.0"` (R-PLUGIN-5).

## 2. Config and discovery

- Group tags on every non-essential field (R-PLUGIN-1); defaults set in `Validate()` (R-PLUGIN-2); bool fields
  that default to true check `rawConfig` for the key (R-PLUGIN-3); credentials carry `sensitive:"true"` (R-PLUGIN-6).
- Name assets with the SDK's MRN helpers and a `zone` setting; asset types are plain strings (R-GO-2).
- Never write the scan time as a creation time, and keep values that drift between identical runs (sizes,
  timestamps) out of metadata, or the second run is not idempotent.
- Read only what the config points at (R-PLUGIN-7).
- A setting listed in `internal/plugin/toollists.go` keeps its meaning in every later version: it never says where a
  secret is sent, since it can be changed without the secret (D-14). It is in `ReadsOnly` there only while none of the
  plugin's writes goes by it.
- When reading one object's details fails (no permission on a schema, a timeout), fail the run, never send the object
  with those fields empty: an empty field wipes what the catalog already holds (R-PLUGIN-8).

## 3. Unit tests and checks

- Tests next to the code, table-driven where it fits. `plugintest.Build` runs the built binary over the real
  wire protocol.
- `make verify-plugin P=<name>` must pass (R-PLUGIN-4), and `go run . --dump-metadata` must show `marmot_version`.

## 4. README

`plugins/<name>/README.md` is the plugin's documentation, published with each release (R-DOC-2). The registry and the
console already render the plugin's metadata, so the README holds only what the metadata cannot (R-DOC-12). Follow
`plugins/airflow/README.md`, `plugins/eks/README.md` or `plugins/sns/README.md`, usually 20 to 40 lines:

- a short intro: what the plugin catalogues and what lineage it draws, in prose;
- `## Supported versions`, when versions behave differently;
- `## Required permissions` or `## Before you start`: scopes, roles, policies and any setup on the vendor's side,
  including what a sign-in method needs there (registering an app, a trust policy);
- `## Naming`, only when an MRN is not obvious or links to another plugin's assets;
- a few sentences on limits a user would otherwise hit, and for people or customer data what is and is not read.

Leave out what the metadata shows: config fields, asset types and their fields, MRN tables, tools, triggers,
sign-in methods and preview. Document those where they are defined instead: every config field's `description`,
every asset field, tool, parameter and trigger has a description that stands alone, because that text is what
users read in the registry and the pipeline form. `make verify-prose` checks the README and the plugin's `label`,
`description` and `Meta` text against R-WRITE-*: labels in sentence case, descriptions one or two plain sentences.
Do not add pages under `web/docs/docs/Plugins/`, and do not edit `internal/plugin/install/core_plugins.json`: it is
pinned after the plugin's first release (D-5).

Add an entry for the plugin to `web/docs/src/data/plugins.ts` (its id, a short display name, its
`Meta.Description` and an icon), without a `docId`; `make verify-prose` fails until it is there.

## 5. End-to-end test

Read `test/e2e/README.md` "Adding a plugin test". Then create `test/e2e/plugins/<name>/` (a `README.md` there is
optional, for a fixture that needs explaining, as in `test/e2e/plugins/elasticsearch`):

1. `compose.yml`: the services the plugin reads, each image pinned by digest, with `mem_limit` and a health check;
   ports published as `127.0.0.1::<port>`.
2. `fixture/`: the seed, a removal step (`remove.sql` or equivalent) and a `break.*` step proving the test can fail.
3. `expected.json`: written from the fixture and a trace of the plugin source **before the first run**, with the
   trace in its `trace` field (R-TEST-3). Never copy it from output.
4. `<name>_test.go` (build tag `e2e`): seed, run as a pipeline with a unique zone, `AssertRunAssets`,
   `AssertCatalog`, a second run with `AssertIdempotentRun`, a removal step and the break step under
   `harness.Breaking()`.
5. An entry in `test/e2e/manifest.json` under `plugins`: `group` (an existing one), `tier` (`A` real service,
   `B` emulator, `C` HTTP fake, `D` untestable with a `reason`), `family`, `gate`, `mem_mb`, `images` with the tag
   in a `# comment`, `notes`. Set `gate: true` unless the image is heavy or the plugin's family already has a
   gated plugin; when it is `false`, say why in `notes`. The manifest is shared: stage only your own hunk (R-PROC-1).
   Leave the console alone (`web/marmot`, such as `assetNames.ts` and icons): it falls back to the provider name.
6. `make e2e-plugins PLUGIN=<name>`. A failure is fixed in the plugin or recorded in `expected_failures.json`
   (R-TEST-1, R-TEST-4); see the `run-e2e-gate` skill.

## Done when

`make verify-plugin P=<name>` and `make e2e-plugins PLUGIN=<name>` pass, the README exists and `make verify`
passes if anything outside `plugins/<name>` changed.
