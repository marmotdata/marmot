# gitlab

The fake is the stack's HTTPS proxy (`fakes/proxy`), serving WireMock mappings for `gitlab.com`. The test leaves
`instance_url` empty, so the plugin calls `https://gitlab.com/api/v4` through `HTTPS_PROXY` and trusts the proxy's
test CA. A self-managed URL would be served the same way under another host name.

Every mapping matches `Authorization: Bearer glpat-e2e-token` and the exact query the plugin sends.

| Endpoint | Fixture |
|---|---|
| `GET /groups?top_level_only=true&min_access_level=10` | e2e-group |
| `GET /groups/100/descendant_groups` | e2e-group/platform (internal) and the private e2e-group/board, which must be left out |
| `GET /groups/100/projects?include_subgroups=true&with_shared=false&order_by=last_activity_at&sort=desc&archived=false` | over two pages: api (in platform, topics, README) on page 1 with `Link: <...page=2...>; rel="next"` and `x-next-page: 2`, web (a fork) on page 2, matched on `page=2` (P2-14), with the private projects payroll and board/papers, which must be left out |
| `GET /projects/{id}/merge_requests?state=opened...`, `/repository/branches`, `/issues?state=opened&confidential=false...` | api: a draft merge request, two branches, an issue with a milestone; web: one branch, whose first request is answered 429 `Retry later` with `Retry-After: 1` once (G3) |
| `GET /projects/{id}/repository/files/{path}/raw?ref=main` | api: CODEOWNERS with a section and README.md; web: 404 for every CODEOWNERS candidate |

`fixture/remove` returns no open issues for api. `fixture/limit` keeps api's merge requests to its members and makes web private. As no merge request is left to send, the plugin lists those of api once more, to name the ones that leave. `fixture/break` changes api's description and drops web (P2-27).

`fixture/tools` (`testTools` in `tools_test.go`, through `fixture/toolcall`, copied from the github fixture with its `env`
for the proxy) serves api by path, failed pipeline 900 with its jobs for `get_pipeline`, the token's user and its issues
(none) and `POST .../issues` for `open_issue`, issue 42 and `PUT .../issues/42` for its undo, merge request 3 and its
`POST .../notes`, branch `main` and `POST .../pipeline` for `trigger_pipeline`, and running pipeline 901 and
`POST .../pipelines/901/cancel`. Each write is matched on its body: the issue and note only with their @-mention broken
by a word joiner and the footer naming run `e2e`. For the merge request tools it serves the trees and blobs of five
commits, `GET .../ci/lint`, `GET .../protected_branches`, the two `POST .../repository/commits` matched on their whole
body, merge request 10 to open, read and close, and merged merge request 11 to revert. It answers the trigger polls (`GET .../pipelines?status=failed`,
`GET .../issues?created_after=`) with nothing. `fixture/watch`, loaded once both watches have started, returns a failed
pipeline on `main` and one on another branch, and a `bug` and a `feature` issue, all stamped `${UPDATED_AT}`, the moment
it is loaded.

Sources: GitLab's REST API reference (API v4, docs for 19.7.0-pre, master, read 2026-12-08), https://docs.gitlab.com/api/rest/#pagination, https://docs.gitlab.com/administration/settings/user_and_ip_rate_limits/, https://docs.gitlab.com/api/groups/,
https://docs.gitlab.com/api/projects/, https://docs.gitlab.com/api/branches/,
https://docs.gitlab.com/api/merge_requests/, https://docs.gitlab.com/api/issues/ and
https://docs.gitlab.com/api/repository_files/#get-raw-file-from-repository. GitLab's OpenAPI v2 description, https://gitlab.com/gitlab-org/gitlab
(`doc/api/openapi/openapi_v2.yaml`, MIT, master, read 2026-12-21), for the pipeline list query, `POST /pipeline` body
and pipeline, job, branch and tag shapes; https://docs.gitlab.com/api/pipelines/, https://docs.gitlab.com/api/notes/,
https://docs.gitlab.com/api/users/, https://docs.gitlab.com/api/commits/, https://docs.gitlab.com/api/repositories/,
https://docs.gitlab.com/api/lint/, https://docs.gitlab.com/api/protected_branches/ (read 2026-12-23) and the issue and merge request pages above for what `fixture/tools` and
`fixture/watch` add. Check these when updating the fake.
