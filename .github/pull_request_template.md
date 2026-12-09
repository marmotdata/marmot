## What and why

<!-- One or two sentences. Link the issue. -->

## Checklist

`make verify` covers the rest; these are the rules no linter checks. Tick what applies or write "n/a".

- [ ] `make verify` passes with `MARMOT_TEST_POSTGRES_DSN` set (R-TEST-2); `make verify-plugin P=<name>` for plugin changes (R-PLUGIN-4)
- [ ] No assertion weakened and no expectation copied from output (R-TEST-1, R-TEST-3)
- [ ] New routes have `WithAuth` and a `RequirePermission` per resource (R-API-3); errors carry no database or connection details (R-API-4)
- [ ] Migrations are additive and new, never edits of released ones (R-DB-1, R-DB-2)
- [ ] Plugin config: defaults in `Validate()`, bool defaults check `rawConfig`, credentials marked `sensitive` (R-PLUGIN-2, R-PLUGIN-3, R-PLUGIN-6)
- [ ] UI uses library components and keeps each section in the page's existing style (R-DS-1, R-DS-5); pages show a no-access state rather than hiding (R-UI-3)
- [ ] Titles name the thing or task, not a slogan (R-WRITE-5)
- [ ] Docs updated in `web/docs/docs` or the plugin's `README.md` (R-DOC-2, R-DOC-3)
- [ ] Agent files hold nothing personal or machine-specific (R-AGENT-1)
