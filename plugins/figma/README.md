The Figma plugin catalogues a design system kept in Figma: the teams you name, their projects and files, and the components, component sets and styles each file publishes as a library. On Enterprise plans it can also catalogue published variable collections, with each variable as a column. Each team contains its projects, each project its files and each file what it publishes; a component set contains its variants. Dev Mode links from a component to a GitHub or GitLab repository become `REFERENCES` edges to that repository, so a design component sits next to the code that builds it.

The plugin reads file metadata and the published library lists only. It never reads comments, version history, file contents or variable values, and it leaves out people altogether: not the creator or last editor of a file, nor who last published a component. A file's last-modified time and version are left out because they change with every edit.

## Before you start

Create a personal access token in Figma under **Settings > Security > Personal access tokens** with these scopes: `projects:read`, `file_metadata:read`, `library_content:read` and `file_dev_resources:read`. Add `folders:read` so that the plugin can tell who may open each project, `file_variables:read` to catalogue variables, and `file_dev_resources:write` for the tools that add and remove Dev Mode links. Reading dev resources and variables needs a Dev or Full seat; variables need a full seat in an Enterprise organization. Everyone who can view assets in Marmot sees what the plugin catalogues.

To connect instead, the Marmot instance needs a Figma OAuth app registered with the same scopes. A private app covers one organization; an app any organization can use goes through Figma's review. Marmot exchanges the connection for an OAuth access token before every run. Without an app, a connected pipeline fails with a message saying so, and you set a token instead.

Figma has no way to list the teams a token belongs to, so name each team by the number after `/team/` in its URL.

## Naming

Teams and projects are named by ID, files by file key, and components, component sets, styles and variable collections by their library key, which stays the same in every file that uses them. A repository is named the way the GitHub plugin (`<owner>.<repo>`) or the GitLab plugin (`<host>.<group>.<project>`) names it, so the edge joins the repository those plugins catalogue. Links to a file, folder, pull request or merge request in a repository count too. When that plugin runs with a zone, map the repository host to it in the repository zones, and name self-hosted GitHub Enterprise or GitLab hosts in the repository hosts. Other links, such as tickets or Storybook pages, appear in the component's metadata but get no edge.

## Content only some may see

With `folders:read`, an invite-only project is left out with its files, unless you name it in `projects`. The run says how many it left out, and a project that became invite-only since the last run leaves the catalogue. A project open to the organization or to the team's workspace stays. Turn on `include_limited` to catalogue every project. This costs one request per team.

Without that scope, the plugin catalogues every project the token can open. Search and assistants read the descriptions of components and styles only in files whose link or project is open to the whole organization, whether or not you name the project; for any other, the asset's `text_closed_reason` says what opens it. An asset with a closed text gets no description made from it.

## Limits

Any failed read fails the whole run, so a denied read never wipes metadata or reads as a removal. Each file costs four to six requests, and a rate-limited read is retried after Figma's `Retry-After`, up to a minute.
