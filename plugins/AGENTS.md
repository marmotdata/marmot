# Plugins

What differs under `plugins/`. The `add-plugin` skill walks through a new plugin end to end.

- Each `plugins/<name>/` is its own Go module and standalone binary: `main.go` calls `pluginsdk.Serve`, the
  code lives in the `<name>/` package. `plugins/postgresql` is the reference.
- `make verify` does not build plugins. Run `make verify-plugin P=<name>` (R-PLUGIN-4). It runs no linter, so
  also run `golangci-lint run --config ../../.github/.golangci.yaml ./...` in the plugin directory.
- Every plugin pins its own `plugin-sdk` version; change it only on purpose, and keep `go` equal to the root
  `go.mod` (R-GO-3).
- `Meta()` declares `MarmotVersion` as a lower bound; CI fails without it (R-PLUGIN-5).
- Config struct tags: `group` (R-PLUGIN-1), `default` documents only (R-PLUGIN-2), bool defaults check
  `rawConfig` (R-PLUGIN-3), `sensitive:"true"` for credentials (R-PLUGIN-6).
- Discovery must be idempotent: two runs over an unchanged source change nothing. Never record the scan time as
  a creation time; report drifting numbers such as sizes as statistics, not metadata.
- A pipeline that stops seeing an asset withdraws it; `web/docs/docs/MRNs/index.md` says what Marmot then does.
  Name assets with the SDK's MRN helpers so that works.
- A partition is a part of its table. Catalogue only the table where you can; where partitions are assets too, give
  the table the metadata field `partition_key` and a `CONTAINS` edge to each, so Marmot shows them as one table.
- A text is open to search and assistants only where the source itself says that everybody may see it, where it gives
  Marmot only what somebody shared with it (a Notion connection, a Box service account, SharePoint's
  `Sites.Selected`), or where `include_limited` says so. Mark such a text with the statistic `marmot.text.open`.
  Store every other text without it, with `text_closed_reason` in the asset's metadata, and send no description made
  from it. Naming something in the config, or a group that holds most people, opens nothing.
- To link to an asset another plugin owns, build its exact MRN, zone included, and send only the edge. Marmot
  never creates the missing end: the run records the edge as `waiting` and succeeds, and the link appears on
  your plugin's next run after the target exists. When the target goes, the edge goes with it. Add an `AttachOnly`
  asset only when you have details to add to the target: it keeps the target and the link in the catalog until
  your next run after the owner withdraws, and two plugins attaching to one asset keep it there for good.
- A text sent as documentation is searched and read by models only when the run also sends the statistic
  `marmot.text.open` with the value 1 for its asset. Send it when everybody who may open the space or repository
  around the text may read it, which a source without limits always means, and never when that isn't known. A space
  or repository that is not open to the whole organisation counts only when somebody chose it, by name or with a
  setting, and not when the login happens to see it. If the plugin can't tell, or its login lacks the right to, send
  the text without the statistic and say why in the asset's metadata as `text_closed_reason`.
- Docs are `plugins/<name>/README.md`, published with each release (R-DOC-2).
- Every plugin has an E2E test in `test/e2e/plugins/<name>` with an entry in `test/e2e/manifest.json`.
- Releases are tagged `plugins/<name>/v<version>` by `scripts/release-plugins.sh --push`. Nothing pins them
  automatically: once the release workflow has published, a `plugin: pin` commit made with
  `go run ./tools/plugin-pin <name>@<version>` updates the version, digest, gallery summary and names of the
  connection settings in `internal/plugin/install/core_plugins.json` (D-5). A test fails on a pin without a
  summary. Index advisories match released versions only, so a security fix needs a tag before `auto_update`
  can offer it.
