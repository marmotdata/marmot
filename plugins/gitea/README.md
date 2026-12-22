The Gitea plugin catalogues the repositories of a Gitea or Forgejo organisation or user, which share one API. Each repository has its topics as tags, its README as documentation and its languages in metadata, and contains its branches, open pull requests, open issues and Actions workflows. An organisation contains its repositories, and packages sit under the repository they are linked to. Beyond containment the plugin draws no lineage; the plugins for dbt, Airflow or Kubernetes know what reads and writes what.

## Required permissions

Create an access token under **Settings > Applications** for a user who can read the repositories to catalogue, such as a member of a read-only team, with only the scopes you use:

- discovery needs `read:repository`, `read:issue`, `read:organization` and `read:user`, and packages need `read:package`;
- the read tools need `read:repository` and `read:issue`;
- the pull request tools need `write:repository`, `write:issue` and `read:user`, and the issue, comment and label tools `write:issue` and `read:user`.

Turn owners from teams off if the token's user may not see the organisation's teams; otherwise a repository's owners are the teams that can write to its code, apart from teams that hold every repository, such as Owners.

Marmot does not ship a Gitea or Forgejo connection for self-hosted servers yet, so set the server URL and token. An API address ending in `/api/v1` works too.

## Limits

Up to 5000 branches, pull requests and issues are read per repository, and a run that would need more fails rather than catalogue part of them. A repository the plugin cannot read also fails the run rather than withdraw it. A rate-limited read is retried after the wait the server asks for, up to a minute.

Links come from the server, so they follow its `ROOT_URL`. A server left on the default public URL detection builds them from the address the plugin calls instead.

A tool runs only once it is switched on, and a change happens only in the repositories listed under **Repositories** in the pipeline's **Tools** settings (`tools.repos`), which is empty unless you set it. The plugin edits existing files only, pushes only to new branches under its prefix, never force-pushes and never touches repository settings. Nothing it reads is redacted: a secret committed to a repository is returned like any other text.
