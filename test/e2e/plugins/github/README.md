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

`fixture/remove` returns the details without issue 9. `fixture/break` changes catalog's description.

Sources: GitHub's OpenAPI description, https://github.com/github/rest-api-description
(`descriptions/api.github.com/api.github.com.json`, API version 2022-11-28), for the users, org repositories and
pagination Link header. GitHub's public GraphQL schema, https://docs.github.com/public/fpt/schema.docs.graphql, for
the `nodes`, `Repository.object`, `refs`, `pullRequests` and `issues` fields the query selects. Check these when
updating the fake.
