The GitLab plugin catalogues the groups and projects of GitLab.com or a self-managed GitLab, and inside each project its branches, open merge requests and open issues. Projects are `Repository` assets, the type the GitHub plugin uses, so one search finds code wherever it lives. Each group contains its subgroups and projects, and each project what is inside it. Labels become tags, assignees become owners, and descriptions and each project's README become documentation. Beyond containment the plugin draws no lineage.

## Required permissions

A personal, group or project access token works; a group access token covers one group, which makes it the narrowest choice. Give it only the scope you use:

- discovery, `get_pipeline` and the triggers need `read_api`;
- `open_issue`, `close_issue`, `reopen_issue`, `comment_on_issue`, `comment_on_merge_request`, `trigger_pipeline` and `cancel_pipeline` need `api`, and a role in the project that may do the same manually: Guest is enough for issues and comments, while starting and cancelling pipelines needs Developer, or whatever a protected branch's protection asks for. Setting pipeline variables also needs the project's **Minimum role to use pipeline variables** (**Settings > CI/CD > Variables**) to include that role; newer projects may allow no one by default.

**Connect to GitLab** asks for `read_api` only, so a connected pipeline discovers and watches but cannot make changes; use an access token with `api` for the tools. For a self-managed instance the connection holds the instance URL. The token is sent only to the GitLab URL and never across a redirect, and plain `http` is refused except on a loopback address.

## Naming

Every MRN starts with the instance's host, so GitLab.com and a self-managed instance never share an asset. A shared project is catalogued only under the group that owns it.

## Limits

Up to 1000 branches, merge requests and issues are read per project. A rate-limited request is retried after `Retry-After`, or until `RateLimit-Reset`, up to a minute. GitLab.com and self-managed instances set their own limits.

A tool runs only once it is switched on, and a change happens only in the projects listed under **Projects** in the pipeline's **Tools** settings (`tools.projects`), which is empty unless you set it. Pipelines are started or cancelled only on the branches and tags `tools.pipeline_refs` lists, with only the variables `tools.pipeline_variables` names, and a pipeline has the project's CI/CD variables, so list only refs an agent may run. `close_issue` and `reopen_issue` act only on issues `open_issue` opened, proven by the receipt it returns, which stops working if the token, or the connection, changes.
