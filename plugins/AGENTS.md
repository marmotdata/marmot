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
- Docs are `plugins/<name>/README.md`, published with each release (R-DOC-2).
- Every plugin has an E2E test in `test/e2e/plugins/<name>` with an entry in `test/e2e/manifest.json`.
- Releases are tagged `plugins/<name>/v<version>` by `scripts/release-plugins.sh --push`. Nothing pins them
  automatically: once the release workflow has published, a `plugin: pin` commit made with
  `go run ./tools/plugin-pin <name>@<version>` updates the version, digest and gallery summary in
  `internal/plugin/install/core_plugins.json` (D-5). A test fails on a pin without a summary. Index advisories match released versions
  only, so a security fix needs a tag before `auto_update` can offer it.
