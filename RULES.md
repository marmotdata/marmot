# Marmot rules

Conventions every change follows. [AGENTS.md](AGENTS.md) is the short guide; cite rules by id in reviews.

1. **R-GO-1** Go comments are one long line in British English, with no Oxford comma and no em dash; *the codebase reads as one voice and wrapped comments churn diffs.*
2. **R-GO-2** Asset types are plain strings sent as they are (`type: "agent"`), never pre-registered in an enum or constant; *types are dynamic and any producer may add one.*
3. **R-PLUGIN-1** Plugin config fields take a `group:"…"` tag (Authentication, Discovery, Advanced, AI enrichment, or another group the plugin already uses), and untagged fields are connection essentials; *the UI lays out the form from these tags, essentials first.*
4. **R-PLUGIN-2** `default` struct tags only document a default, so `Validate()` sets every default explicitly; *nothing reads the tag at runtime.*
5. **R-PLUGIN-3** A bool field that defaults to true checks whether its key is present in `rawConfig` before applying the default; *Go's zero value cannot tell "unset" from `false`.*
6. **R-PLUGIN-4** Each plugin is built, vetted and tested on its own with `GOWORK=off` (`make verify-plugin P=<name>`); *plugins pin different `plugin-sdk` versions and CI has no `go.work`.*
7. **R-API-1** New integrations send lineage through `/lineage/direct` and `/lineage/batch`, not OpenLineage `RunEvent`s; *the direct endpoints are simpler and carry Marmot's own model.*
8. **R-API-2** A change to a handler, its annotations or a type it returns regenerates `docs/` with `make swagger` in the same commit; *`docs/` feeds the SDKs and `make verify` fails on drift.*
9. **R-UI-1** User-facing text is a Paraglide message (`m.key()`), never a literal in a `.svelte` or `.ts` file; *every string must be translatable.*
10. **R-UI-2** New strings go in `web/marmot/messages/en.json`; add or change another catalogue only when the person you are working for can review that language, otherwise leave it alone; *Paraglide falls back to English, and a translation nobody can check is worse than the fallback.*
11. **R-UI-3** Navigation and pages are shown to everyone, with a plain no-access state where the viewer lacks permission, and raw permission names never appear in the UI; *hidden features look missing, and permission ids mean nothing to users.*
12. **R-UI-4** Creating things uses a modal for small creates, a Blade when starting from a list, a sectioned page for complex objects and a wizard only for pipelines, and view pages edit inline; *one predictable pattern per size of task.*
13. **R-DOC-1** User docs go in `web/docs/docs`, and root `docs/` holds only generated swagger; *anything hand-written in `docs/` is overwritten or confuses the generator.*
14. **R-DOC-2** Plugin docs are hand-maintained in `web/docs/docs/Plugins/<Name>.md` and updated with the plugin; *there is no doc generator any more.*
15. **R-TEST-1** Never delete, skip or weaken an assertion, or change an expected value to match observed output; a failing test is fixed in the code or recorded as an expected failure with a reason; *tests are the only verifier a change has.*
16. **R-TEST-2** `make verify` passes, with `MARMOT_TEST_POSTGRES_DSN` set, before work is handed back; *database tests skip silently without it.*
