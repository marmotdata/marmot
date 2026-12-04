The GitLab plugin catalogues the groups and projects of GitLab.com or a self-managed GitLab, and inside each project its branches, open merge requests and open issues. Projects are catalogued as `Repository` assets, the same type the GitHub plugin uses, so one search finds code wherever it lives.

| Asset | Name | What it carries |
| --- | --- | --- |
| Group | `acme/data` | Visibility, URL, description |
| Repository | `acme/data/pipelines` | Default branch, visibility, archived, fork origin, stars, forks, open issues, last activity and URL, topics as tags, the README as documentation and, optionally, owners from CODEOWNERS |
| Branch | `acme/data/pipelines:main` | Whether it is the default, protected or merged, and its last commit and its date. Only active branches by default |
| Merge Request | `acme/data/pipelines!12` | Open merge requests: title, state, draft, source and target branch, whether it comes from a fork, author, assignees (its owners), reviewers and labels, with the description as documentation |
| Issue | `acme/data/pipelines#34` | Open issues: title, author, assignees (its owners), labels, milestone, due date and comment count, with the description as documentation |

Each group `CONTAINS` its subgroups and projects, and each project what is inside it. Labels become tags. Up to 1000 branches, merge requests and issues are read per project. Every MRN starts with the instance's host, so GitLab.com and a self-managed instance never share an asset.

By default (`branches: active`) only these branches are catalogued: the default branch, the source branch of each open merge request from the project itself (not a fork), and any branch whose last commit is within `branch_max_age_days` (30). GitLab's branch list carries each branch's last commit date, so this costs no extra requests. Set `branches: all` for every branch.

Without `groups`, the plugin catalogues the top-level groups you are a member of, with their subgroups. Shared projects are left out: a project is catalogued under the group that owns it. `projects` narrows that to named projects; named projects alone are read one by one, with the group each sits in.

Owners can be read from CODEOWNERS (`CODEOWNERS`, `docs/CODEOWNERS` or `.gitlab/CODEOWNERS`): the owners of the last catch-all `*` rule outside any section. It is off by default.

## Connected (OAuth)

On a Marmot with a GitLab connection, click **Connect to GitLab**. For a self-managed instance, the connection holds its URL. Marmot sets `token` and `instance_url` before each run; the plugin never sees the refresh token or the app's secret.

| Scope | Needed for |
| --- | --- |
| `read_api` | Everything the plugin does, including reading the README and CODEOWNERS through the API |

## Token

Set `token` to a personal, group or project access token with the `read_api` scope, and `instance_url` to your instance for self-managed GitLab (GitLab.com is the default). A group access token covers exactly one group, which makes it the narrowest choice. The token is sent as `Authorization: Bearer`, only to `instance_url`, and never followed across a redirect; plain `http` is refused except on a loopback address.

```yaml
instance_url: "https://gitlab.example.com"
token: "${GITLAB_TOKEN}"
groups:
  - "acme/data"
include_codeowners: true
```

## Settings

| Setting | Default | What it does |
| --- | --- | --- |
| `instance_url` | `https://gitlab.com` | The instance root, such as `https://gitlab.example.com` |
| `token` | required without a connection | Access token with `read_api` |
| `groups` | your top-level groups | Only these groups, by full path |
| `projects` | all | Only these projects, by full path |
| `include_subgroups` | true | Catalogue subgroups and their projects |
| `include_archived` | false | Catalogue archived projects |
| `include_readme` | true | Attach each project's README as documentation |
| `include_codeowners` | false | Set owners from CODEOWNERS |
| `include_branches` | true | Catalogue branches |
| `branches` | `active` | `active` or `all` |
| `branch_max_age_days` | 30 | How recent a commit keeps a branch active, from 1 to 3650 |
| `include_merge_requests` | true | Catalogue open merge requests |
| `include_issues` | true | Catalogue open issues |
| `max_projects` | 2000 | Most projects in one run |

## Limits

Lists are read 100 at a time, following GitLab's `Link` headers, and only on the instance's own API. A rate-limited request (429) is retried after `Retry-After`, or until `RateLimit-Reset`, up to a minute. GitLab.com and self-managed instances set their own limits.
