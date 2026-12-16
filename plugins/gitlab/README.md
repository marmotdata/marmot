The GitLab plugin catalogues the groups and projects of GitLab.com or a self-managed GitLab, and inside each project its branches, open merge requests and open issues. Projects are `Repository` assets, the type the GitHub plugin uses, so one search finds code wherever it lives. Each group CONTAINS its subgroups and projects, and each project what is inside it. Labels become tags, assignees become owners, and descriptions and each project's README become documentation. Every MRN starts with the instance's host, so GitLab.com and a self-managed instance never share an asset.

Without `groups`, the plugin catalogues the top-level groups you are a member of, with their subgroups. A shared project is catalogued only under the group that owns it.

By default only active branches are catalogued: the default branch, the source branch of each open merge request from the project itself, and any branch with a commit in the last `branch_max_age_days`. This costs no extra requests.

Owners can also be read from CODEOWNERS (`CODEOWNERS`, `docs/CODEOWNERS` or `.gitlab/CODEOWNERS`): the owners of the last catch-all `*` rule outside any section.

## Signing in

On a Marmot with a GitLab connection, select **Connect to GitLab**. It asks for the `read_api` scope, and for a self-managed instance the connection holds the instance URL.

Otherwise, set `token` to a personal, group or project access token with the `read_api` scope. A group access token covers one group, which makes it the narrowest choice. The token is sent only to `instance_url` and never across a redirect, and plain `http` is refused except on a loopback address.

## Limits

Up to 1000 branches, merge requests and issues are read per project. A rate-limited request is retried after `Retry-After`, or until `RateLimit-Reset`, up to a minute. GitLab.com and self-managed instances set their own limits.
