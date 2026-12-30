# figma

The fake is the stack's HTTPS proxy (`fakes/proxy`), serving WireMock mappings for `https://api.figma.com`.
The plugin has no endpoint setting, so it reaches the fake through `HTTPS_PROXY`. Every mapping matches the
`X-Figma-Token: e2e-figma-token` header, which is how a personal access token is sent.

| Request | Fixture |
|---|---|
| `GET /v1/teams/1001/projects` | team Design: Design system and Marketing site |
| `GET /v2/teams/1001/folders` | both projects, open to everyone in the plan |
| `GET /v1/projects/{id}/files` | Core library; Landing and Old icons |
| `GET /v1/files/{key}/meta` | name, editor type and URL, with creator and last editor user objects (traps) |
| `GET /v1/files/LIBCORE1/components` | Variant=Primary (a variant of Button) and Avatar |
| `GET /v1/files/LIBCORE1/component_sets` | Button, with a two-line description |
| `GET /v1/files/{key}/styles` | Brand/Primary and Body/Regular; Old icons publishes Shadow/Old |
| `GET /v1/files/LIBCORE1/dev_resources` | on Button a GitHub file URL and a Storybook URL, on Avatar a Linear URL, and one on a page node |
| `GET /v1/files/{key}/variables/published` | Colour tokens with three variables; empty for the other files |
| `GET /v1/files/LIBCORE1/comments`, `/versions` | privacy traps the plugin must never call |

Every component and style carries a `user` with the handle `e2e-trap-handle` and the email
`e2e-trap@private.example`, and the comment and version text holds `E2E-TRAP-COMMENT`; the test fails if any of
them reaches an asset. The Button set's GitHub dev resource must yield a `REFERENCES` edge to
`mrn://asset/repository/github/e2e-acme.web-ui`, which nothing in the run catalogues, so it is listed under
`unresolved_lineage`.

`fixture/remove` drops Old icons from Marketing site's files. `fixture/limit` makes Design system invite-only. `fixture/break` renames and redescribes Button.

Source: Figma's published OpenAPI description of the REST API, version 0.47.0,
https://github.com/figma/rest-api-spec/blob/main/openapi/openapi.yaml (MIT licence, read 2026-12-20), for paths,
security headers and object shapes: library lists under `meta`, `FrameInfo` with `containingComponentSet`,
`DevResource`, `PublishedVariable` and `PublishedVariableCollection`, and the `User` object. Check these when
updating the fake.
