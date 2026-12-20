# asana

The fake is the stack's HTTPS proxy (`fakes/proxy`), serving WireMock mappings for `https://app.asana.com/api/1.0`.
The plugin has no endpoint setting, so it reaches the fake through `HTTPS_PROXY`.

Each mapping matches:

- the `Authorization: Bearer e2e-asana-token` header (a personal access token; a connected pipeline sends its OAuth access token the same way);
- `limit` (100) on every list, `offset` absent on a first page and equal to the previous page's `next_page.offset` after it;
- the exact `opt_fields` the plugin asks for, so a change that starts asking for more about people fails here.

| Request | Fixture |
|---|---|
| `GET /workspaces` | Acme, an organization |
| `GET /workspaces/1001/teams` | two pages: Data Platform, then Marketing |
| `GET /teams/{gid}/projects?archived=false` | Data Platform: Warehouse migration (owner, status update, created from a template, Priority and Estimate custom field settings) and Legacy ETL; Marketing: Campaign Q1 |
| `GET /projects/{gid}/sections` | To do and Done; Backlog; Untitled section |
| `GET /projects/{gid}/tasks?completed_since=now` | Move the orders table (assignee, tag `blocked`); Retire the nightly job (a milestone); none |
| `GET /portfolios?workspace=1001` | Data roadmap, with a status update |
| `GET /portfolios/5101/items` | Warehouse migration, Campaign Q1 and Board projects (3999, a project the run does not catalogue) |
| `GET /workspaces/1001/custom_fields` | Priority (enum, with a disabled option and a `created_by`) and Estimate (number) |
| `GET /goals?workspace=1001` | Reliable data (workspace level, Q4 FY26) and Migrate the warehouse (Data Platform) |
| `GET /goal_relationships?supported_goal={gid}` | Migrate the warehouse is a sub-goal of Reliable data, which Data roadmap supports; Warehouse migration and a task support Migrate the warehouse |

`fixture/remove` drops Legacy ETL from Data Platform's projects. `fixture/break` renames and redescribes Warehouse migration.

Source: Asana's published OpenAPI description of the REST API, https://github.com/Asana/openapi/blob/master/defs/asana_oas.yaml
(read 2026-12-20), for paths, query parameters, `opt_fields` names and object shapes: answers under `data`, compact objects as
`{gid, resource_type, name}`, status updates with a `title`, and lists paged with `limit`, `offset` and `next_page`. Check these when updating the fake.
