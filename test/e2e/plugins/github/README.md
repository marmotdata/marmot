# github

The fake is the stack's HTTPS proxy (`fakes/proxy`), serving WireMock mappings for `api.github.com`. The plugin's
`base_url` must be https, so the test leaves it empty. The plugin then calls `https://api.github.com` through
`HTTPS_PROXY`, and the proxy answers with a certificate signed by the stack's test CA.

REST mappings match `Authorization`, `Accept: application/vnd.github+json` and `X-GitHub-Api-Version: 2022-11-28`.

| Endpoint | Fixture |
|---|---|
| `GET /users/e2e-org` | an Organization |
| `GET /orgs/e2e-org/repos?type=all&per_page=100`, then the `rel="next"` Link `GET /organizations/9000001/repos?...&page=2` | catalog (public, topics, licence), legacy (archived, out of scope), secret (private, out of scope); then tools (a fork) |
| `POST /graphql`, the plugin's repository details query for both node ids | README and CODEOWNERS blobs by alias, branches, one open pull request, two closed ones (one from a `marmot/` branch, kept; one not, dropped) and one open issue |

GraphQL reports `hasNextPage: true` for tools' branches, so the plugin reads them through REST:
`GET /repos/e2e-org/tools/branches?per_page=100` returns main with a `Link` `rel="next"` to
`/repositories/56066331/branches?per_page=100&page=2`, which returns next (P2-14).

`fixture/remove` returns the details without issue 9. `fixture/break` changes catalog's description and drops tools
from the second page of repositories (P2-27). `fixture/ratelimit` (`TestGitHubGraphQLRateLimit`) answers the first
GraphQL query as GitHub reports a GraphQL primary rate limit: HTTP 200, a `RATE_LIMITED` error,
`x-ratelimit-remaining: 0` and `x-ratelimit-reset` two seconds ahead
(https://docs.github.com/en/graphql/overview/rate-limits-and-query-limits-for-the-graphql-api, read 2026-12-08). The
plugin retries only 403 and 429, so it falls back to REST endpoints the fake does not serve and fails that test
(audit B7).

Sources: GitHub's OpenAPI description, https://github.com/github/rest-api-description
(`descriptions/api.github.com/api.github.com.json`, API version 2022-11-28, main, info 1.1.4, read 2026-12-08), for the users, org repositories and
pagination Link header. GitHub's public GraphQL schema, https://docs.github.com/public/fpt/schema.docs.graphql, for
the `nodes`, `Repository.object`, `refs`, `pullRequests` and `issues` fields the query selects. Check these when
updating the fake.
