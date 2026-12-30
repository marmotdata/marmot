The GitLab plugin catalogues the groups and projects of GitLab.com or a self-managed GitLab, and inside each project its branches, open merge requests and open issues. Projects are `Repository` assets, the type the GitHub plugin uses, so one search finds code wherever it lives. Each group contains its subgroups and projects, and each project what is inside it. Labels become tags, assignees become owners, and descriptions and each project's README become documentation. Beyond containment the plugin draws no lineage.

## Required permissions

A personal, group or project access token works; a group access token covers one group, which makes it the narrowest choice. Everyone who can view assets in Marmot sees what the plugin catalogues, so what only some may see is left out; see [Content only some may see](#content-only-some-may-see). In a private project it needs the Reporter role to read branches and merge requests. Give the token only the scope you use:

- discovery, `get_pipeline`, `list_files`, `read_file`, `read_merge_request` and the triggers need `read_api`;
- `open_merge_request` and `undo_merge_request` need `api` and the Developer role;
- `open_issue`, `close_issue`, `reopen_issue`, `comment_on_issue`, `comment_on_merge_request`, `trigger_pipeline` and `cancel_pipeline` need `api`, and a role in the project that may do the same manually: Guest is enough for issues and comments, while starting and cancelling pipelines needs Developer, or whatever a protected branch's protection asks for. Setting pipeline variables also needs the project's **Minimum role to use pipeline variables** (**Settings > CI/CD > Variables**) to include that role; newer projects may allow no one by default.

**Connect to GitLab** asks for `read_api` only, so a connected pipeline discovers and watches but cannot make changes; use an access token with `api` for the tools. For a self-managed instance the connection holds the instance URL. The token is sent only to the GitLab URL and never across a redirect, and plain `http` is refused except on a loopback address.

## Content only some may see

What is narrower than the group around it is left out, and a line in the run says how much was:

- a private subgroup or project in a public or internal group, with all that's in it;
- the issues, merge requests or code of a public or internal project that are set to **Only project members**. A project without its code has no branches, merge requests, README or CODEOWNERS in the catalog;
- a confidential issue.

Something limited later leaves the catalog with the next run. What people wrote on it in Marmot is put away and comes back with it. `read_file`, `list_files`, `read_merge_request` and `get_pipeline` leave out the same, and answer for a limited project as if it weren't there.

To have a limited subgroup or project in the catalog, name it in `groups` or `projects`. One named in `tools.projects` can be read by the tools, and a trigger reads the projects its own settings name. Search and assistants read a README, issue or merge request only when GitLab shows it to everyone on the instance: naming a private project catalogues it, and the asset's `text_closed_reason` says what opens its texts. `include_limited` brings in everything limited except confidential issues.

A private top-level group is catalogued, with the private projects in it, because GitLab makes its members members of all of them. Who the members of a group are isn't looked at, nor what each role may see. So connect with an account that sees only the groups everyone may see, or name the ones to catalogue. The check takes no request in a run, and at most one in a read tool. A run that finds no open issue at all, or no merge request or branch, also lists those kept for members, to tell Marmot which have to leave the catalog.

## Naming

Every MRN starts with the instance's host, so GitLab.com and a self-managed instance never share an asset. A shared project is catalogued only under the group that owns it.

## Changing files

`open_merge_request` proposes a change to a project's files and never makes it: it commits to a new branch named after `tools.branch_prefix`, and a person merges. The commit is built on the commit the plan showed, and is refused if the base branch moved since. `undo_merge_request` closes an open merge request, reopens a closed one, and for a merged one opens another that reverts it. A branch prefix that a protected branch rule covers is refused, because protected branches get the protected CI/CD variables.

A pipeline on the new branch runs that branch's CI files before anyone reviews them. So a change to `.gitlab-ci.yml`, to the project's own CI file, to a file either includes or runs as a child pipeline, or to anything under `.gitlab` is refused unless `tools.allow_ci_changes` is on. If the project's CI file is kept in another project or at a URL, or GitLab finds it invalid, every YAML file is refused, because the plugin cannot tell which ones it includes.

Scripts a job calls are not recognised. Nor are this project's files when CI kept elsewhere includes them, which the plan warns about for a child pipeline from another project. So protect the CI/CD variables that deploy.

Only existing UTF-8 text files are changed. Symbolic links, submodules, files in Git LFS and files with line breaks other than LF and CRLF are refused. A merge that GitLab does not record as one merge or squash commit, or that touched a path with characters outside ASCII, has to be reverted manually.

## Limits

Issues, merge requests or branches that one project refuses the token leave the catalog too, and a run whose token is refused them by every project fails. Up to 1000 branches, merge requests and issues are read per project. A rate-limited request is retried after `Retry-After`, or until `RateLimit-Reset`, up to a minute. GitLab.com and self-managed instances set their own limits.

A tool runs only once it is switched on, and a change happens only in the projects listed under **Projects** in the pipeline's **Tools** settings (`tools.projects`), which is empty unless you set it. Tools and the issue trigger leave out confidential issues as discovery does: commenting on, closing or reopening one is refused in the same words as for an issue that isn't there, and `open_issue` won't report again a finding whose issue somebody made confidential. Where a project makes new issues confidential, the task run that opened an issue can still comment on, close and reopen it. Pipelines are started or cancelled only on the branches and tags `tools.pipeline_refs` lists, with only the variables `tools.pipeline_variables` names, and a pipeline has the project's CI/CD variables, so list only refs an agent may run. `close_issue` and `reopen_issue` act only on issues `open_issue` opened, proven by the receipt it returns, which stops working if the token, or the connection, changes.
