The Atlassian plugin catalogues an Atlassian Cloud site: Jira projects and their issues, and Confluence spaces and their pages, so the runbook for a pipeline and the tickets open against it sit in the catalogue next to it.

Jira and Confluence are one plugin because they are one site behind one sign-in: a single Atlassian connection, cloud id and credential reach both. Either can be turned off with `include_jira` or `include_confluence`.

| Asset | Provider | Name | What it carries |
| --- | --- | --- | --- |
| Project | Jira | Its name | Key, type, style, category, lead (its owner), URL, description |
| Issue | Jira | Its key, such as `ENG-12` | Summary, status and status category, type, priority, assignee (its owner), reporter, parent and labels, with its description as documentation |
| Space | Confluence | Its name | Key, type, owner, URL, description |
| Page | Confluence | Its title | Owner, version, parent, URL, with its content as documentation |

Each project `CONTAINS` its issues. A page hangs under its parent page, and a top-level page, or one inside a folder or whiteboard, under its space. Issue labels become tags. Descriptions and pages, stored by Atlassian as ADF, are converted to markdown and kept up to 128 KiB each.

Issues are open ones by default: anything not in a done status. Turn on `include_closed_issues` for all of them. Up to `max_issues_per_project` (1000) issues are read per project, most recently updated first, and up to `max_pages_per_space` (2000) pages per space. Personal spaces are left out unless `include_personal_spaces` is on or the space is named in `spaces`. Every MRN starts with the site's host, so two sites never share an asset.

## Connected (OAuth)

On a Marmot with an Atlassian connection, click **Connect to Atlassian** and choose the site. Marmot sets `token` to an OAuth access token before each run, and the plugin calls the site through `api.atlassian.com/ex/jira/<cloud id>` and `/ex/confluence/<cloud id>`, finding the cloud id from the sites the token was granted. If the token reaches more than one site, set `site_url` to the one to catalogue.

The scopes Marmot asks for, all read-only:

| Scope | Needed for |
| --- | --- |
| `read:jira-work` | Jira projects and issue search |
| `read:space:confluence` | Confluence spaces |
| `read:page:confluence` | Confluence pages and their content |
| `read:user:confluence` | Page and space owners, by name. Without it owners are left out |
| `offline_access` | Marmot refreshing the token; the plugin never sees the refresh token |

Jira user names arrive with each issue and project, so no Jira user scope is needed.

## Token

Set `site_url`, `email` and `token` to an [API token](https://id.atlassian.com/manage-profile/security/api-tokens) of an account that can browse the projects and view the spaces to catalogue. The plugin then calls the site directly with basic authentication. An account with read-only access is the safest choice, as an API token carries its account's permissions.

A token set without an email is taken to be an OAuth access token and used through the gateway, as a connected pipeline's is.

```yaml
site_url: "https://acme.atlassian.net"
email: "catalog@acme.com"
token: "${ATLASSIAN_API_TOKEN}"
projects:
  - "ENG"
spaces:
  - "ENG"
```

## Settings

| Setting | Default | What it does |
| --- | --- | --- |
| `site_url` | required with an email | The site, such as `https://acme.atlassian.net` |
| `email`, `token` | required without a connection | Account email and API token |
| `include_jira` | true | Catalogue Jira projects |
| `projects` | all | Only these Jira projects, by key |
| `include_issues` | true | Catalogue open issues |
| `include_closed_issues` | false | Catalogue issues in a done status too |
| `include_confluence` | true | Catalogue Confluence spaces |
| `spaces` | all | Only these spaces, by key |
| `include_personal_spaces` | false | Catalogue personal spaces too |
| `include_content` | true | Attach issue descriptions and page content as documentation |
| `max_issues_per_project` | 1000 | Most issues read per project |
| `max_pages_per_space` | 2000 | Most pages read per space |

## APIs and limits

Projects come from Jira's `/rest/api/3/project/search`, issues from the enhanced JQL search `/rest/api/3/search/jql` (the older `/rest/api/3/search` is deprecated), and spaces, pages and users from Confluence's v2 API. A rate-limited request (429, or a 503 with `Retry-After`) is retried after Atlassian's `Retry-After`, up to a minute; a quota that resets later fails the run.
