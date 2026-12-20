The GitLab plugin catalogues the groups and projects of GitLab.com or a self-managed GitLab, and inside each project its branches, open merge requests and open issues. Projects are `Repository` assets, the type the GitHub plugin uses, so one search finds code wherever it lives. Each group contains its subgroups and projects, and each project what is inside it. Labels become tags, assignees become owners, and descriptions and each project's README become documentation. Beyond containment the plugin draws no lineage.

## Required permissions

The plugin needs the `read_api` scope. A personal, group or project access token works; a group access token covers one group, which makes it the narrowest choice. **Connect to GitLab** asks for the same scope, and for a self-managed instance the connection holds the instance URL. The token is sent only to the GitLab URL and never across a redirect, and plain `http` is refused except on a loopback address.

## Naming

Every MRN starts with the instance's host, so GitLab.com and a self-managed instance never share an asset. A shared project is catalogued only under the group that owns it.

## Limits

Up to 1000 branches, merge requests and issues are read per project. A rate-limited request is retried after `Retry-After`, or until `RateLimit-Reset`, up to a minute. GitLab.com and self-managed instances set their own limits.
