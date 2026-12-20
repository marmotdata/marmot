The Sentry plugin catalogues the organisations, teams, projects, cron monitors and alerts of a Sentry account, so the error monitoring behind a service sits next to it in the catalogue. A team's projects hang under it, code mappings link each project to its GitHub or GitLab repository, and cron monitors and alerts link to the projects they watch.

| Asset | MRN | Lineage |
|---|---|---|
| Organization | `mrn://asset/organization/sentry/<org>` | `CONTAINS` each team, and each project without a team |
| Team | `mrn://asset/team/sentry/<org>.<team>` | `CONTAINS` each project the team owns |
| Project | `mrn://asset/project/sentry/<org>.<project>` | `DEPENDS_ON` from each GitHub or GitLab repository its code mappings point at |
| Cron monitor | `mrn://asset/cron-monitor/sentry/<org>.<project>.<monitor>` | `FEEDS` its project |
| Alert | `mrn://asset/alert/sentry/<org>.<alert-id>` | `FEEDS` from each project whose monitors it listens to |

Assets are named by slugs and IDs, so renaming a project in Sentry renames the asset and keeps everything people added to it. A project's teams become its owners.

A repository is named the way the GitHub plugin (`mrn://asset/repository/github/<owner>.<repo>`) or the GitLab plugin (`mrn://asset/repository/gitlab/<host>.<group>.<project>`) names it, so the edge joins the repository those plugins catalogue. When that plugin runs with a zone, map the repository host to it in `repository_zones`. A GitHub Enterprise host with no entry is sent as a host hint, which Marmot resolves to the zone that host belongs to. Repositories on other hosts, such as Bitbucket, appear by name in the project's `repositories` but get no edge.

Metadata holds what stays put between runs. Event counts, check-in times, the latest release and when an alert last fired change all the time, so they are left out. Releases are not catalogued: there is one for every deploy. The `list_recent_releases` tool reads them instead.

## Signing in

On a Marmot with a Sentry connection, select **Connect to Sentry**. Marmot exchanges the connection for an OAuth access token from a Sentry public integration before every run. A Marmot without a Sentry integration configured cannot use a connected pipeline, and the run fails with a message saying so; set a token instead.

Otherwise, create an organisation auth token under **Settings > Auth Tokens**, or a personal token with `org:read`, `project:read`, `team:read` and `alerts:read`, and set it as `token`. Tools that change issues also need `event:write`.

Set `url` to `https://de.sentry.io` for an organisation in the EU region, or to the address of a self-hosted Sentry. The address must use https.

## Configuration

```yaml
url: "https://sentry.io"
token: "${SENTRY_AUTH_TOKEN}"
organizations:
  - "acme"
repository_zones:
  github.example.com: "corp"
tags:
  - "sentry"
```

| Setting | Default | What it does |
|---|---|---|
| `url` | `https://sentry.io` | Address of Sentry |
| `token` | | Auth token, asked for only without a connection |
| `organizations` | | Slugs of the organisations to catalogue; empty catalogues every one the token can see |
| `projects` | | Slugs of the projects to catalogue; empty catalogues every project |
| `include_teams` | `true` | Catalogue teams |
| `include_monitors` | `true` | Catalogue cron monitors |
| `include_alerts` | `true` | Catalogue alerts, with one more request for the monitors behind them |
| `include_code_mappings` | `true` | Read repositories and code mappings as lineage |
| `repository_zones` | | Marmot zone of the GitHub or GitLab plugin for each repository host |
| `tools.projects` | | Projects whose issues tools may change, as `organization/project`; empty allows no changes |

## Removal and failures

A project, team or other object that Sentry stops returning is withdrawn on the next run, as the MRNs page of the Marmot docs describes. A cron monitor or alert of a project outside `projects` is left out with it. Any read that fails fails the whole run, such as a list the token may not read, so a denied read never wipes metadata or reads as a removal. An organisation named in `organizations` that the token cannot see fails the run too. Alerts need a Sentry recent enough to have the workflows API; on an older self-hosted Sentry, turn `include_alerts` off.

Lists are read page by page, up to 200 pages of one kind. A rate-limited read is retried after Sentry's `Retry-After`, up to a minute.

## Tools

Tools run only in a runner that allows them. Reads need nothing beyond the token and read only organisations and projects the settings above include. Every change needs the issue's project in `tools.projects`.

| Tool | Changes | Risk | Undone by |
|---|---|---|---|
| `list_unresolved_issues` | Nothing: a project's unresolved issues, most recently seen first, up to 100 | Read | |
| `get_issue` | Nothing: one issue with a summary of its latest event | Read | |
| `list_recent_releases` | Nothing: a project's latest releases, up to 50 | Read | |
| `resolve_issue` | Resolves an unresolved issue | Bounded | `unresolve_issue` |
| `unresolve_issue` | Makes a resolved issue unresolved | Bounded | `resolve_issue` |
| `assign_issue` | Assigns an issue to a team or member of the organisation, or unassigns it | Bounded | `assign_issue` with the previous assignee |
| `ignore_issue` | Ignores an unresolved issue for 30 minutes to 7 days | Bounded | `unignore_issue` |
| `unignore_issue` | Stops ignoring an issue ignored until a set time | Bounded | `ignore_issue` for the time that was left |
| `comment_on_issue` | Adds a comment naming the task run | Bounded | `delete_issue_comment` |
| `delete_issue_comment` | Deletes a comment the plugin added | Bounded | `comment_on_issue` |

Each change is planned first. Execution reads the issue again and refuses when its status, substatus, assignee or ignore time changed since the plan. `unignore_issue` leaves an issue ignored forever or until a count alone, because its undo could not put that back.

`get_issue` returns the exception types and messages, the in-app stack frames (file, function and line, without source or variables) and the environment, release and runtime tags of the latest event. It never returns user, request, context or breadcrumb data, or an assignee's email address. Titles, culprits and messages come back marked untrusted, because applications and the people using them write them.

## Trigger

The `issue_needs_attention` trigger watches the projects its policy names in one organisation. It fires when an unresolved issue is new, regressed or escalating (new and regressed by default) at or above `min_level` (`error` by default). It fires once per issue and condition, and again each time an issue regresses or escalates anew. Each poll reads the 100 most recently seen unresolved issues of each project. Each event names the issue, its project, level, priority and counts, and carries the title only as untrusted detail.
