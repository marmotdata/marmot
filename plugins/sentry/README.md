The Sentry plugin catalogues the organisations, teams, projects, cron monitors and alerts of a Sentry account, so the error monitoring behind a service sits next to it in the catalogue. A team's projects hang under it, code mappings link each project to its GitHub or GitLab repository, and cron monitors and alerts link to the projects they watch. A project's teams become its owners.

Event counts, check-in times, the latest release and when an alert last fired change all the time, so they are left out. Releases are not catalogued, as there is one for every deploy; the `list_recent_releases` tool reads them instead. The `get_issue` tool returns exception types and messages, in-app stack frames without source or variables, and a few tags of the latest event, and never returns user, request, context or breadcrumb data, or an assignee's email address.

## Before you start

Create an organisation auth token under **Settings > Auth Tokens**, or a personal token with `org:read`, `project:read`, `team:read` and `alerts:read`. Tools that change issues also need `event:write`.

To connect instead, the Marmot instance needs a Sentry public integration configured; Marmot exchanges the connection for an OAuth access token from it before every run. Without one, a connected pipeline fails with a message saying so, and you set a token instead.

## Naming

Assets are named by slugs and IDs, for example `mrn://asset/project/sentry/acme.checkout`. A repository is named the way the GitHub plugin (`<owner>.<repo>`) or the GitLab plugin (`<host>.<group>.<project>`) names it, so the edge joins the repository those plugins catalogue. When that plugin runs with a zone, map the repository host to it in the repository zones. A GitHub Enterprise host with no entry is sent as a hint, which Marmot resolves to the zone that host belongs to. Repositories on other hosts, such as Bitbucket, appear by name in the project's metadata but get no edge.

## Limits

Any failed read, such as a list the token may not read, fails the whole run, so a denied read never wipes metadata or reads as a removal. Lists are read page by page, up to 200 pages of one kind, and a rate-limited read is retried after Sentry's `Retry-After`, up to a minute.
