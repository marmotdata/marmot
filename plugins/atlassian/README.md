The Atlassian plugin catalogues an Atlassian Cloud site: Jira projects and their issues, and Confluence spaces and their pages, so the runbook for a pipeline and the tickets open against it sit in the catalogue next to it. Jira and Confluence share one plugin because they are one site behind one sign-in.

Each project contains its issues. A page hangs under its parent page, and a top-level page, or one inside a folder or whiteboard, under its space. Project leads, issue assignees and page and space owners become owners, and issue labels become tags. Issue descriptions and page content are converted from Atlassian's ADF to markdown and attached as documentation, up to 128 KiB each.

## Connected (OAuth)

On a Marmot with an Atlassian connection, select **Connect to Atlassian** and choose the site. Marmot sets `token` to an OAuth access token before each run. If the token reaches more than one site, set `site_url` to the one to catalogue. The scopes Marmot asks for, all read-only:

| Scope | Needed for |
| --- | --- |
| `read:jira-work` | Jira projects and issue search |
| `read:space:confluence` | Confluence spaces |
| `read:page:confluence` | Confluence pages and their content |
| `read:user:confluence` | Page and space owners, by name. Without it owners are left out |
| `offline_access` | Marmot refreshing the token; the plugin never sees the refresh token |

Jira user names arrive with each issue and project, so no Jira user scope is needed for discovery.

Tools and triggers need more than discovery. Add these when you switch some of them on:

| Scope | Needed for |
| --- | --- |
| `write:jira-work` | Creating, commenting on, transitioning, assigning, labelling, linking and deleting issues |
| `read:jira-user` | Checking that an issue can be assigned to someone |
| `search:confluence` | Searching pages |
| `write:page:confluence` | Creating and editing draft pages |
| `delete:page:confluence` | Discarding a draft page the plugin wrote |

## API token

Create an [API token](https://id.atlassian.com/manage-profile/security/api-tokens) for an account that can browse the projects and view the spaces to catalogue, and set it with that account's email and `site_url`. An API token carries all its account's permissions, so use an account with read-only access unless the pipeline's tools are meant to write. A token set without an email is treated as an OAuth access token.

For tools, that account needs the Jira project permissions Create issues, Add comments, Transition issues, Assign issues, Edit issues, Link issues and Delete issues in the projects tools may use, and Add and Delete page in the Confluence spaces tools may use.

## What the tools may change

Tools act only on issues in the Jira projects listed in `tools.jira_projects` and pages in the spaces listed in `tools.confluence_spaces`; with both empty, no tool reads or writes anything. Issue searches and page searches are confined to those projects and spaces. Every issue a tool writes carries a `marmot.task_run` issue property naming the task run, and every description, comment and draft page it writes ends with a line naming it. An issue is deleted only if the plugin created it and nothing else has happened to it since, so undoing a create stops working once someone works on the issue. Confluence tools write only drafts that have never been published: no tool publishes a page or edits a published one.

## Limits

- Only open issues (not in a done status) are read unless you include closed ones. Issues are read most recently updated first, up to the per-project limit, and pages up to the per-space limit. Issues past the limit leave the catalog.
- Personal spaces are left out unless you include them or name the space.
- Every MRN starts with the site's host, so two sites never share an asset.
- A rate-limited request (429, or a 503 with `Retry-After`) is retried after Atlassian's `Retry-After`, up to a minute; a quota that resets later fails the run.
