The Microsoft 365 plugin catalogues SharePoint, OneDrive and Microsoft Teams through Microsoft Graph, so the runbook in a document library, the list a team tracks its datasets in and the channel where a pipeline's alerts land sit in the catalog next to the data they describe. It reads only the sites, teams and drives you name, never the whole tenant.

Each site's document libraries are read as a tree: the site holds its libraries, lists and pages, a library holds its folders and files, and a folder holds what is in it. A team holds its channels and its SharePoint site, where its channel files are kept. The text of each site page becomes its documentation, up to 128 KiB per page. File content is not read during discovery.

A request Graph refuses, a folder that cannot be listed or a page whose content cannot be read fails the run, so a partial read never removes what the catalog holds. A rate-limited or overloaded request (429, 503 or 504) is retried after Graph's `Retry-After`, up to a minute.

## What it catalogs

| Asset type | MRN | Lineage |
|---|---|---|
| Site | `mrn://asset/site/sharepoint/<site-id>` | CONTAINS its libraries, lists and pages |
| Library | `mrn://asset/library/sharepoint/<drive-id>` | CONTAINS its top-level folders and files |
| Folder | `mrn://asset/folder/sharepoint/<drive-id>.<item-id>` | CONTAINS its folders and files |
| File | `mrn://asset/file/sharepoint/<drive-id>.<item-id>` | |
| List | `mrn://asset/list/sharepoint/<list-id>` | |
| Page | `mrn://asset/page/sharepoint/<page-id>` | |
| Team | `mrn://asset/team/microsoft-teams/<team-id>` | CONTAINS its channels and its site |
| Channel | `mrn://asset/channel/microsoft-teams/<channel-id>` | |

A drive named in `drives` whose type is OneDrive (`business` or `personal`) and the folders and files in it use the provider `onedrive` in place of `sharepoint`. Assets are named by their ID, which survives a rename or a move; the name shown is the item's own and a file's `path` metadata says where it sits. Set `zone` when you catalog more than one tenant.

A list keeps its visible columns, with their type, whether they are required and their description. Document libraries also appear in Graph as lists, and are catalogued once, as libraries; hidden lists are left out. Lists are catalogued without their items.

Owners come from the Microsoft 365 group: a team's owners own the team, and the owners of the group a site belongs to own the site and its libraries. A file, page or list is owned by the person who created it. Set `include_owners: false` to leave owners out. A site that belongs to no group has no owners.

`max_files` caps the folders and files one run lists, 10,000 by default. A run that reaches it logs a warning, and what lies beyond the cap is not catalogued.

## Sign in

Create an app registration in Microsoft Entra ID and give it these Microsoft Graph application permissions, with an administrator's consent:

| Permission | Needed for |
|---|---|
| `Sites.Read.All` | Sites, libraries, folders, files, lists and pages. `Sites.Selected` works too, once the app is granted read access to each site |
| `Team.ReadBasic.All` | Teams |
| `Channel.ReadBasic.All` | Channels |
| `GroupMember.Read.All` | Owners, unless `include_owners` is off |

Then sign in in one of these ways:

| Sign-in | Settings |
|---|---|
| Marmot's identity | `tenant_id` and `client_id`. Add a federated credential to the app registration that trusts Marmot's issuer; the Connect step shows it with your pipeline's values filled in. No secret is stored |
| Client secret | `tenant_id`, `client_id` and `client_secret` |
| Connect to Microsoft 365 | On a Marmot with a Microsoft 365 connection, select **Connect to Microsoft 365** and sign in. Marmot sets `access_token` before each run, and the plugin sees what the person who connected can see |

`access_token` also takes an Entra access token for Microsoft Graph directly.

## Configuration

| Setting | What it does |
|---|---|
| `sites` | Sites by URL, such as `https://contoso.sharepoint.com/sites/Finance`, or by site ID |
| `teams` | Team IDs. With `include_team_sites`, on by default, each team's site is catalogued too |
| `drives` | Other drive IDs, such as a person's OneDrive |
| `include_files`, `include_lists`, `include_pages`, `include_page_content` | Leave out folders and files, lists, pages or page content. All on by default |

## Tools

On a runner that allows tools, the plugin offers typed tools. Reads reach anything the sign-in can read. Posts reach only the teams in `tools.teams`, and file writes only Markdown files in the drives in `tools.libraries`; both are empty by default, which allows no writes. Each write runs only against the state its plan saw.

| Tool | What it does | Risk |
|---|---|---|
| `read_file` | Reads a Markdown, text, CSV, JSON, YAML, XML or HTML file, or a Word document's text, up to 64 KiB | Read |
| `read_page` | Reads a site page's text, up to 64 KiB | Read |
| `list_channel_messages` | Reads up to 50 recent messages of a channel, each cut at 2 KiB | Read |
| `post_channel_message` | Posts a plain text message to a channel | Costly, cannot be undone |
| `reply_to_message` | Replies in a message's thread, refused when the message changed after the plan | Costly, cannot be undone |
| `create_markdown_file` | Creates a Markdown file, refused when one is already there | Bounded, undone by deleting it |
| `update_markdown_file` | Replaces a Markdown file's content | Bounded, undone by restoring the version it replaced |
| `delete_markdown_file` | Moves a Markdown file of at most 64 KiB to the recycle bin | Bounded, undone by creating it again |
| `restore_file_version` | Makes an earlier version of a Markdown file current | Bounded, undone by restoring the version it replaced |

What the read tools return was written by people in your tenant, and Marmot treats it as untrusted. A post's text is sent as plain text, so it cannot mention anyone or hide a link, and every post ends with a line naming the task run that sent it. Every call also carries the task run in its user agent.

Microsoft Graph lets only a signed-in person post to a channel, and offers no way for an app to delete a channel message, so the two posting tools need a pipeline connected to Microsoft 365 or a delegated `access_token`, and they cannot be undone. The file tools need `Sites.ReadWrite.All`, or `Sites.Selected` with write access to the library, and the message reads need `ChannelMessage.Read.All`. Writes match the file's eTag, so a file someone changed after the plan is never overwritten. No tool changes permissions, sharing, lists or any file that is not Markdown.

## Triggers

| Trigger | Fires for |
|---|---|
| `new_file` | Each file added, after the watch starts, to the libraries a runner's policy names, in any folder |
| `channel_keyword` | Each new top-level message in the channels a runner's policy names, as `<team-id>/<channel-id>`, that contains one of its keywords, ignoring case |

Both poll Graph's delta queries, every five minutes unless the policy sets `interval_minutes`, and read only what changed since the last poll. `channel_keyword` needs `ChannelMessage.Read.All`; its event carries the message text as untrusted detail.
