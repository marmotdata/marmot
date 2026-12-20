# linear

The fake is the stack's HTTPS proxy (`fakes/proxy`), serving WireMock mappings for `POST https://api.linear.app/graphql`.
The plugin has no endpoint setting, so it reaches the fake through `HTTPS_PROXY`.

Each mapping matches:

- the `Authorization: lin_api_e2e` header (a personal API key is sent without `Bearer`);
- the operation in `$.query`;
- `$.variables.first` (50);
- the `after` cursor, or its absence;
- `$.variables.team`, for team-scoped queries.

| Operation | Fixture |
|---|---|
| `organization { name urlKey }` | E2E Org, `e2e-org` |
| `query Teams` | two pages: ENG, then OPS (OPS is filtered out by config) |
| `query Projects` | Data Platform (ENG) and Ops Tooling (OPS only, dropped) |
| `query Issues` (open issues, ENG) | ENG-1 in a project with labels, estimate, cycle and assignee shown by display name; ENG-2 with no project or people |
| `query Cycles` (ENG) | an unnamed active cycle and a named one |

`fixture/tools` serves the calls the tool check sends through `fixture/toolcall`, which runs the plugin binary over the
plugin protocol with the proxy in its environment. Each mapping also matches the `User-Agent` naming the task run
`task_run:e2e`:

| Operation | Fixture |
|---|---|
| `query GetIssue` (ENG-1, two comments) | ENG-1 with a blocks relation to ENG-2 and two comments |
| `query SearchIssues` | the `IssueFilter` built from team ENG, state type started and label Bug; returns ENG-1 |
| `query ToolIssue`, `query ToolStates` (ENG) | ENG-1 in In Progress; the team's Todo, In Progress and Done states |
| `mutation IssueUpdate` | ENG-1 moved to Done by state ID |
| `query ToolTeam`, `mutation IssueCreate` | team ENG by key; an issue whose description ends in the task run footer, answered as ENG-3 |

`fixture/remove` drops ENG-2 from the open issues. `fixture/break` retitles ENG-1 and drops the second open issue (P2-27).

Source: Linear's public GraphQL schema, https://github.com/linear/linear/blob/master/packages/sdk/src/schema.graphql,
and the API guide at https://developers.linear.app/docs/graphql/working-with-the-graphql-api (pagination,
authentication, filtering, mutations). The responses carry only the fields the plugin's queries select, as a GraphQL server returns them.
Check these when updating the fake.
