# Docs site (web/docs)

What differs in the Docusaurus site. Package manager: pnpm.

- User docs are Markdown in `docs/`. Edit only those. `versioned_docs/` and `versions.json` are release
  snapshots that CI writes (R-DOC-3).
- Plugin docs are `plugins/<name>/README.md` at the repository root, not pages here (R-DOC-2).
- The repository's root `docs/` is generated swagger, never Markdown (R-DOC-1).
- A change to behaviour, config or the API updates its page in the same change (R-DOC-3). Setting names and
  defaults must match `pkg/config`.
- When a page moves or is removed, add a redirect in `docusaurus.config.ts` next to the existing ones.
- Writing follows R-WRITE-* and pages follow R-DOC-4 to R-DOC-11: read `.agents/skills/write-docs/SKILL.md` before
  writing or restructuring a page. `make verify-prose` checks the patterns; add `VALE_LEVEL=warning` for the rest.
- A new page must be added to `sidebars.ts` to appear (R-DOC-10).
- Site pages and components under `src/` use the published `@marmotdata/react`, `@marmotdata/css` and
  `@marmotdata/tokens` packages and follow R-DS-*.
- Build with `pnpm install && pnpm build`; broken links only warn, so check the output for them.
