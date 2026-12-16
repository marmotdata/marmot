---
name: add-api-endpoint
description: Use when adding or changing a REST endpoint in the Marmot server. Covers the core service, the handler and route with auth and permissions, swagger annotations, make swagger, SDK regeneration, a permission migration when needed, tests and user docs.
---

# Add an API endpoint

`internal/api/v1/glossary` is a compact example: `handler.go` lists routes, `operations.go` holds handlers.

## 1. Domain logic

First check that no endpoint or store query already returns the data (`git grep` the route paths and the store);
extend that instead of adding a near-duplicate. Put the logic in the service under `internal/core/<concept>/`
(service, store, Postgres repository), not in the handler. A list endpoint takes a limit or pages its results. A schema change needs a migration first (`add-migration` skill).

## 2. Handler and route

1. Add the handler method in `internal/api/v1/<concept>/`. Decode the request, call the service, write JSON with
   the helpers in `internal/api/v1/common`.
2. Add a `common.Route` in the package's `Routes()` with `common.WithAuth(...)` and one
   `common.RequirePermission(h.userService, "<resource>", "<action>")` per resource it reads or changes (R-API-3).
   Add `common.WithRateLimit` for search or expensive reads.
3. A new package's handler is constructed in `internal/api/v1/server.go` next to the others.
4. A new permission (`resource`, `action`) is seeded by a migration that inserts into `permissions` and grants it
   in `role_permissions`; see `000056_plugin_serve.sql`.
5. Errors: return a generic message; never a database error, connection string or secret (R-API-4).
6. A body larger than 10 MiB needs a route entry in `bodyLimits` in `internal/cmd/run.go` (D-6).

## 3. Swagger

Annotate the handler like its neighbours: `@Summary`, `@Description`, `@Tags`, `@Param`, `@Security ApiKeyAuth`,
`@Security BearerAuth`, `@Success`, every `@Failure`, a unique `@ID`, `@Router`. Then run `make swagger` and commit
`docs/` in the same change (R-API-2). Never edit `docs/` by hand (R-DOC-1).

## 4. SDKs

Run `make sdk-generate` (needs Docker for Python). It regenerates `sdk/go/internal/gen`,
`sdk/python/src/marmot/generated` and the TypeScript models. When the endpoint belongs in the SDKs, add the
hand-written wrapper in Go (`sdk/go/<area>.go`) and TypeScript (`sdk/ts/src/resources/<area>.ts`); Python
re-exports the generated `<Tag>Api` classes, so a new swagger tag is added to `sdk/python/src/marmot/__init__.py`.
See `sdk/AGENTS.md`. Run `make sdk-lint sdk-test`. If regeneration also changes files your endpoint does not touch,
the SDKs had drifted from `docs/`: keep only your hunks and say so in your hand-back.

Providers and asset types are stored as producers send them (`PostgreSQL`, not `postgresql`), so a filter on them
matches case-insensitively like the search filters do, and tests use the real casing.

## 5. Tests

- Handler tests in the package with `pgtest.TempDB(t)` for a real database; see `internal/api/v1/users/*_test.go`.
  Call the route through its middleware, as the `wire` helper in `internal/api/v1/users/oauth_authz_test.go` does,
  so the auth and permission checks run in the test.
- Cover the permission check: a caller without the permission gets 403.
- MCP tools that expose the same data render catalog text with the `internal/mcp/render.go` helpers (R-MCP-1).

## 6. Docs

Update the page in `web/docs/docs` that covers the feature, in the same change (R-DOC-3). Swagger feeds the API
reference; describe the behaviour, not the parameters. An endpoint with no feature page of its own (a new read of
existing data) gets a short example under its resource in `web/docs/docs/SDK/index.md`.

## Done when

`make verify` passes (it fails on swagger drift), and `make sdk-test` passes when the SDKs changed.
