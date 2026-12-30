# Wiki.js fixture

A real Wiki.js 2.5 (the official `ghcr.io/requarks/wiki:2` image, pinned by digest) on PostgreSQL 16, tier A.

Wiki.js has no environment setting for the first administrator: on an empty database it starts in setup mode. The test finishes setup the way the setup wizard's form does, by posting the administrator, the site URL and telemetry off to `/finalize`, waits for Wiki.js to restart, and signs in with the GraphQL `authentication.login` mutation. With that session it turns API access on (`authentication.setApiState`), creates a group holding only `read:pages`, `read:source`, `write:pages` and `manage:pages` on every path and `write:groups`, takes reading away from guests, creates a Staff group with Bob in it that reads everything but `people`, and makes two API keys with `authentication.createApiKey`: one for that group, which the pipeline uses, and a full-access one for the tools. It then creates Ada with `users.create`, signs in as her, and seeds the pages with `pages.create`: a visual-editor home page, a Markdown runbooks page written by Ada and a deploy page under it. Wiki.js picks page IDs, so the test passes the IDs it gets back to `expected.json` as variables.

Privacy traps: a pay page at `people/pay-bands` that Staff may not read, an unpublished salary draft that the runbooks page links to, a comment on the runbooks page, and the administrator's and Ada's email addresses. None may reach the catalog.

The tool calls and the trigger run the built plugin over its gRPC protocol through `fixture/toolcall`, against the same wiki.

- Removal: deleting the deploy page withdraws it and the runbooks folder.
- Limiting: Staff may no longer read the home page, which withdraws it.
- Break: the deploy page is deleted before the first run.

Over a full run Wiki.js peaked at about 190 MB and PostgreSQL at about 50 MB, inside their 384 MB and 128 MB limits.
