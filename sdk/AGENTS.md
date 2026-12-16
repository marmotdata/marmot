# SDKs (sdk/)

Three clients generated from `docs/swagger.yaml`, plus hand-written code around them.

| SDK | Generated (never edit) | Hand-written | Checks |
|---|---|---|---|
| Go (`sdk/go`, own module) | `internal/gen` (go-swagger) | `<area>.go` services, `client.go`, `auth/` | `make sdk-go-lint sdk-go-test` |
| Python (`sdk/python`, uv) | `src/marmot/generated` (openapi-generator in Docker) | `client.py`, `auth/`, `integrations/`, exports in `__init__.py` | `make sdk-py-lint sdk-py-test` |
| TypeScript (`sdk/ts`, pnpm) | `src/_gen`, `src/_models.ts` | `src/resources/<area>.ts`, `client.ts`, `auth/` | `make sdk-ts-lint sdk-ts-test` |

- Change the API first, run `make swagger`, then `make sdk-generate` (all three) or `make sdk-<lang>-generate`.
  Commit the regenerated code with the change that caused it; if regeneration touches unrelated files, keep only
  your hunks and report the drift so it lands as its own commit.
- Never fix generated code by hand: fix the swagger annotations in `internal/api` and regenerate.
- Go uses `GOWORK=off` and the root `go.mod`'s `go` version (R-GO-3). Types alias the generated models.
- Python: ruff, mypy and pytest through uv; supports Python 3.10 and later.
- TypeScript: biome and vitest.
- `make verify` does not run the SDK checks; run them when anything under `sdk/` or `docs/` changes.
- User docs for the SDKs are in `web/docs/docs/SDK/`.
