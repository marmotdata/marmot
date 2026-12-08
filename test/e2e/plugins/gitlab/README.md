# gitlab

The fake is the stack's HTTPS proxy (`fakes/proxy`), serving WireMock mappings for `gitlab.com`. The test leaves
`instance_url` empty, so the plugin calls `https://gitlab.com/api/v4` through `HTTPS_PROXY` and trusts the proxy's
test CA. A self-managed URL would be served the same way under another host name.

Every mapping matches `Authorization: Bearer glpat-e2e-token` and the exact query the plugin sends.

| Endpoint | Fixture |
|---|---|
| `GET /groups?top_level_only=true&min_access_level=10` | e2e-group |
| `GET /groups/100/descendant_groups` | e2e-group/platform (internal) |
| `GET /groups/100/projects?include_subgroups=true&with_shared=false&order_by=last_activity_at&sort=desc&archived=false` | over two pages: api (in platform, topics, README) on page 1 with `Link: <...page=2...>; rel="next"` and `x-next-page: 2`, web (a fork) on page 2, matched on `page=2` (P2-14) |
| `GET /projects/{id}/merge_requests?state=opened...`, `/repository/branches`, `/issues?state=opened...` | api: a draft merge request, two branches, an issue with a milestone; web: one branch, whose first request is answered 429 `Retry later` with `Retry-After: 1` once (G3) |
| `GET /projects/{id}/repository/files/{path}/raw?ref=main` | api: CODEOWNERS with a section and README.md; web: 404 for every CODEOWNERS candidate |

`fixture/remove` returns no open issues for api. `fixture/break` changes api's description and drops web (P2-27).

Sources: GitLab's REST API reference (API v4, docs for 19.7.0-pre, master, read 2026-12-08), https://docs.gitlab.com/api/rest/#pagination, https://docs.gitlab.com/administration/settings/user_and_ip_rate_limits/, https://docs.gitlab.com/api/groups/,
https://docs.gitlab.com/api/projects/, https://docs.gitlab.com/api/branches/,
https://docs.gitlab.com/api/merge_requests/, https://docs.gitlab.com/api/issues/ and
https://docs.gitlab.com/api/repository_files/#get-raw-file-from-repository. GitLab also publishes a partial OpenAPI
v2 description in its repository, `doc/api/openapi/openapi_v2.yaml`. Check these when updating the fake.
