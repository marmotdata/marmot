The Atlassian plugin catalogues an Atlassian Cloud site: Jira projects and their issues, and Confluence spaces and their pages, so the runbook for a pipeline and the tickets open against it sit in the catalogue next to it. Jira and Confluence share one plugin because they are one site behind one sign-in.

Each project contains its issues. A page hangs under its parent page, and a top-level page, or one inside a folder or whiteboard, under its space. Project leads, issue assignees and page and space owners become owners, and issue labels become tags. Issue descriptions and page content are converted from Atlassian's ADF to markdown and attached as documentation, up to 128 KiB each.

## Pages, issues and projects only some may see

Everyone who can view assets in Marmot sees what the plugin catalogues, so what is narrower than the space or project around it is left out:

- a Confluence page that only some may view, and every page below it. A folder, whiteboard or database that only some may view takes its pages with it. A page with limits on editing alone is catalogued.
- a Jira issue with a security level or restricted to some roles.
- a private Jira project, unless `projects` names it.

Something given such a limit later leaves the catalog with the next run. What people wrote on it in Marmot is put away and comes back with it. An open issue still shows the key of a limited parent that the run did not read, because it is closed or past the limit. A page whose limits cannot be told is left out too, as is one under a Smart Link in the page tree, for which Confluence gives none. A space or company-managed project that only some may see is still catalogued when the account sees it, so use an account that sees only what everyone may, or name the ones to catalogue.

Search and assistants read the texts only where Atlassian says that everyone may see them. For any other text, `text_closed_reason` says what opens it, and people still see it in Marmot:

- a page is read in a space that anyone may view without signing in, or that the default group of all Confluence users, `confluence-users-<site>`, may view. Naming a group needs an email and API token: a connected pipeline can't read groups.
- an issue is read in a project whose permission scheme lets anyone, or any logged-in user, browse it. Jira tells that only to those who administer the project.

If your account sees only what everyone may, turn on `include_limited` to open all the texts. Naming a space or project in `spaces` or `projects` only narrows what is read.

Confluence gives each page's limits separately, so a run makes one more request for each page and for each folder, whiteboard or database that holds pages. It makes one more for each space and project too, and one for each group that may view a space.

## Connected (OAuth)

On a Marmot with an Atlassian connection, select **Connect to Atlassian** and choose the site. Marmot sets `token` to an OAuth access token before each run. If the token reaches more than one site, set `site_url` to the one to catalogue. The scopes Marmot asks for, all read-only:

| Scope | Needed for |
| --- | --- |
| `read:jira-work` | Jira projects and issue search |
| `read:space:confluence` | Confluence spaces |
| `read:page:confluence` | Confluence pages and their content |
| `read:folder:confluence`, `read:whiteboard:confluence`, `read:database:confluence` | Whether a folder, whiteboard or database is for some people only. Without them the pages in one are left out |
| `read:user:confluence` | Page and space owners, by name. Without it owners are left out |
| `offline_access` | Marmot refreshing the token; the plugin never sees the refresh token |

Jira user names arrive with each issue and project, so no Jira user scope is needed for discovery.

Tools and triggers need more than discovery. Add these when you switch some of them on:

| Scope | Needed for |
| --- | --- |
| `write:jira-work` | Creating, commenting on, transitioning, assigning, labelling, linking and deleting issues |
| `read:jira-user` | Checking that an issue can be assigned to someone |
| `search:confluence` | Searching pages. A search also needs `read:page:confluence` to read who may view each page it finds; without it the search returns nothing and says which scope is missing. A page held by a folder, whiteboard or database the token may not read is left out of the results. The plugin's log names the scope then, and so does a search that finds nothing |
| `write:page:confluence` | Creating and editing draft pages |
| `delete:page:confluence` | Discarding a draft page the plugin wrote |

## API token

Create an [API token](https://id.atlassian.com/manage-profile/security/api-tokens) for an account that can browse the projects and view the spaces to catalogue, and set it with that account's email and `site_url`. An API token carries all its account's permissions, so use an account with read-only access unless the pipeline's tools are meant to write. A token set without an email is treated as an OAuth access token.

For tools, that account needs the Jira project permissions Create issues, Add comments, Transition issues, Assign issues, Edit issues, Link issues and Delete issues in the projects tools may use, and Add and Delete page in the Confluence spaces tools may use.

## What the tools may change

Tools act only on issues in the Jira projects listed in `tools.jira_projects` and pages in the spaces listed in `tools.confluence_spaces`; with both empty, no tool reads or writes anything. Issue searches and page searches are confined to those projects and spaces. Every issue a tool writes carries a `marmot.task_run` issue property naming the task run, chat turn or MCP call, and every description, comment and draft page it writes ends with a line naming it. An issue is deleted only if the plugin created it and nothing else has happened to it since, so undoing a create stops working once someone works on the issue. Confluence tools write only drafts that have never been published and that Marmot wrote: no tool publishes a page or edits a published one.

Tools and triggers leave out what discovery leaves out. A search doesn't return an issue or page only some may see, or an attachment or comment on such a page, and any other tool answers for one as if it weren't there. Comments on an issue that only a role or group may see are left out too. In a project that gives new issues a security level, only the task run, chat turn or MCP call that created an issue can comment on it, move it to another status or undo creating it. Jira and Confluence search everything the account can read, though, so a search can show that a word stands in a comment limited to a role or group, or that an issue only some may see hangs on an open one. Where that matters, use an account that can read neither. For each page a page search returns it makes one more request to read the page's limits and one or two for each folder or page above it, up to four at a time. It stops after 125 hits, 250 requests or 30 seconds, and an issue search after 500 issues, and the answer says so.

## Limits

- Only open issues (not in a done status) are read unless you include closed ones. Issues are read most recently updated first, up to the per-project limit, and pages up to the per-space limit. Issues past the limit leave the catalog, as do pages past it in a space with pages only some may view.
- Personal spaces are left out unless you include them or name the space.
- Every MRN starts with the site's host, so two sites never share an asset.
- A rate-limited request (429, or a 503 with `Retry-After`) is retried after Atlassian's `Retry-After`, up to a minute; a quota that resets later fails the run.
