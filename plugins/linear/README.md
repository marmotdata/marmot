The Linear plugin catalogues a Linear workspace's teams, projects and issues, and optionally its cycles, so the project behind a pipeline and the issues open against it sit in the catalogue next to it.

| Asset | Name | What it carries |
| --- | --- | --- |
| Team | Its name | Key, whether it works in cycles, URL |
| Project | Its name | Status, progress, start and target dates, teams and lead (its owner), with its content as documentation |
| Issue | Its identifier, such as `ENG-12` | Title, state, priority, estimate, due date, assignee (its owner), creator, project, cycle and labels, with its description as documentation |
| Cycle | `ENG cycle 7`, or its name | Dates, whether it is current and progress. Off by default; only current and upcoming cycles |

Each team `CONTAINS` its projects and cycles. An issue hangs under its project when the project is catalogued, and under its team otherwise. Labels become tags.

Issues are open ones by default: anything not completed or cancelled. Turn on `include_closed_issues` for all of them. Up to `max_issues_per_team` (1000) are read per team, most recently updated first.

## Connected (OAuth)

On a Marmot with a Linear connection, click **Connect to Linear**. Marmot asks for the `read` scope only, stores a `connection` in the pipeline and sets `token` before each run. The plugin sends it as `Authorization: Bearer`.

## Token

Create a personal API key under **Settings > Security & access** in Linear and set `token` to it. Linear lets a key be limited to reading; do so. A key (it starts `lin_api_`) is sent as `Authorization: <key>`, without `Bearer`, as Linear requires; any other token is taken to be an OAuth access token.

| Scope | Needed for |
| --- | --- |
| `read` | Everything the plugin does |

```yaml
token: "${LINEAR_API_KEY}"
teams:
  - "ENG"
include_cycles: true
```

## Settings

| Setting | Default | What it does |
| --- | --- | --- |
| `token` | required without a connection | Personal API key or OAuth access token |
| `teams` | all | Only these teams, by key |
| `include_projects` | true | Catalogue projects. A project is kept when one of its teams is |
| `include_issues` | true | Catalogue open issues |
| `include_closed_issues` | false | Catalogue completed and cancelled issues too |
| `include_cycles` | false | Catalogue current and upcoming cycles |
| `include_descriptions` | true | Attach project content and issue descriptions as documentation |
| `max_issues_per_team` | 1000 | Most issues read per team |

## Limits

Linear allows 2,500 requests an hour for an API key and 5,000 for an OAuth app, and caps the complexity of each query, so issues are read 50 at a time. A rate-limited query (HTTP 429, `RATELIMITED`) is retried after Linear's `Retry-After`, up to a minute; a longer wait fails the run.
