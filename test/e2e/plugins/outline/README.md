# Outline fixture

A real Outline 1.13 (`outlinewiki/outline`, pinned by digest) on Postgres and Redis, tier A.

Outline signs people in only through an external identity provider or an emailed link, and a test stack has neither. Once Outline has run its migrations and passed its health check, the test writes the workspace, two people and their API keys straight into Postgres with `fixture/seed.sql`. Outline stores an API key as the SHA-256 of its secret, and a secret is `ol_api_` followed by 38 letters and digits. Everything else (collections, documents, a group, the archived page) is created through Outline's API with the admin's key. The plugin reads with the member's `read`-scoped key.

Outline picks collection and group IDs itself, so the test passes them to `expected.json` as variables; document IDs are fixed through `documents.create`'s `id`.

- Removal: `documents.delete` moves On-call to the trash.
- Break: the runbook is archived before the first run, which archives Orders pipeline under it too.
