The Gitea plugin catalogues the repositories of a Gitea or Forgejo organisation or user, which share one API. Each repository has its topics as tags, its README as documentation and its languages in metadata. Inside each repository it catalogues branches, open pull requests, open issues and Actions workflows, linked by CONTAINS edges. An organisation becomes an asset that contains its repositories, and with `include_packages` on, the owner's packages hang under the repository they are linked to. Private and archived repositories are left out unless asked. With `include_teams` on, a repository's owners are the organisation's teams that can write to its code; a team that holds every repository, such as Owners, is left out. Beyond containment the plugin draws no lineage; the plugins for dbt, Airflow or Kubernetes know what reads and writes what.

By default only active branches are catalogued: the default branch, the head of each open pull request from the repository itself, and any branch with a commit in the last `branch_max_age_days`. Up to 5000 branches, pull requests and issues are read per repository, and a run that would need more fails rather than catalogue part of them. A rate-limited read is retried after the wait the server asks for, up to a minute.

Links come from the server, so they follow its `ROOT_URL`. A server left on the default public URL detection builds them from the address the plugin calls instead.

| Asset | MRN |
| --- | --- |
| Organization | `mrn://asset/organization/gitea/<owner>` |
| Repository | `mrn://asset/repository/gitea/<owner>.<repo>` |
| Branch | `mrn://asset/branch/gitea/<owner>.<repo>.<branch>` |
| Pull Request, Issue | `mrn://asset/pull-request/gitea/<owner>.<repo>.<number>`, `mrn://asset/issue/gitea/<owner>.<repo>.<number>` |
| Workflow | `mrn://asset/workflow/gitea/<owner>.<repo>.<path>` |
| Package | `mrn://asset/package/gitea/<owner>.<type>.<name>` |

## Required permissions

Create an access token under **Settings > Applications** for a user who can read the repositories to catalogue, such as a member of a read-only team, with only the scopes you use:

| For | Token scopes |
| --- | --- |
| Discovery | `read:repository`, `read:issue`, `read:organization`, `read:user` |
| Packages (`include_packages`) | `read:package` |
| Read tools | `read:repository`, `read:issue` |
| Pull request tools | `write:repository`, `write:issue`, `read:user` |
| Issue, comment and label tools | `write:issue`, `read:user` |

Turn `include_teams` off if the token's user may not see the organisation's teams. A repository the plugin cannot read fails the run rather than withdraw it.

## Signing in

On a Marmot with a Gitea or Forgejo connection, select **Connect to Gitea** instead of pasting a token, and Marmot swaps the connection for a token before each run. Marmot does not ship such a connection for self-hosted servers yet, so a connected pipeline that reaches the plugin without a token fails, saying so. Until then, set `url` and `token`.

`url` is the server's address, such as `https://git.example.com`; a pasted API address ending in `/api/v1` works too. Plain `http` is accepted only for a server on the same machine.

## Tools

The plugin can propose changes through pull requests and issues, label them, and read files, pull requests and issues. Tools run on a runner, a `marmot ingest` process you run with the token, and a change happens only if both of its files allow it. The pipeline file's `tools` block says which repositories may change, and an empty `repos` allows no writes:

```yaml
name: gitea-analytics
runs:
  - gitea:
      url: https://git.example.com
      owner: analytics
      tools:
        repos: ["pipelines"]
        branch_prefix: "marmot/"
```

The policy file names each tool the runner serves and how many people must approve it; anything it leaves out is refused:

```bash
marmot ingest -c pipeline.yaml --serve --allow-tools --policy policy.yaml --audit-log audit.jsonl
```

```yaml
sources:
  gitea-analytics:
    tools:
      read_issue: {}
      comment_on_issue:
        approvals: 1
        params:
          repo: {values: [pipelines]}
      delete_issue_comment:
        approvals: 0
```

List an undo's inverse tool too if undo should work.

| Tool | Does | Undone by |
| --- | --- | --- |
| `open_pull_request` | Commits up to 10 edits to a new branch and opens a pull request | `close_pull_request` |
| `close_pull_request`, `reopen_pull_request` | Closes or reopens one of the plugin's pull requests | each other |
| `comment_on_pull_request`, `delete_comment` | Comments on a pull request, or deletes the plugin's own comment | each other |
| `open_issue`, `close_issue`, `reopen_issue` | Opens an issue once per request or `fingerprint`, or closes or reopens the plugin's own | each other |
| `comment_on_issue`, `delete_issue_comment` | Comments on an issue, or deletes the plugin's own comment | each other |
| `add_label`, `remove_label` | Adds or removes a repository or organisation label on an issue or pull request | each other |
| `read_file`, `read_pull_request`, `list_pull_requests`, `read_issue` | Read only, no approval needed | |

Every write is previewed and runs only if what it acts on is still exactly as previewed. Edits replace text that occurs once in an existing file; the plugin cannot create, delete or rename files. A `fingerprint` names the finding a change fixes, so a finding already proposed returns the open pull request or issue, and one already closed is refused rather than proposed again.

### Safety

- The plugin pushes only to new branches under `tools.branch_prefix`, never force-pushes, never deletes another branch and never touches repository settings. It closes and reopens only pull requests from its own branches and issues its token's user opened, and deletes only comments that user wrote with the plugin's marker.
- Changes to `.gitea`, `.forgejo` and `.github` workflows and actions are refused unless `tools.allow_ci_changes` is set, since a pull request from a branch in the repository runs its own workflow changes with the repository's secrets before anyone reviews it.
- `add_label` refuses an exclusive (scoped) label, since adding one silently removes the others in its scope and undo could not restore them.
- Writes to archived repositories are refused, and so is any tool on a repository the discovery settings leave out.
- File contents, pull request and issue text and comments are written by anyone who can push or comment, so every read is marked untrusted. Nothing is redacted: a secret committed to a repository is returned like any other text.

## Triggers

| Trigger | Fires |
| --- | --- |
| `issue_labeled` | Once per open issue or pull request in the watched `repos` that carries one of the watched `labels`, the first time it is seen updated after the watch starts |
| `workflow_run_failed` | Once per Actions run in the watched `repos`, optionally on given `branches`, that fails after the watch starts. Needs a server with the Actions runs API |

Both poll every `poll_seconds`, 60 by default and at least 30. Titles travel only as untrusted detail. A token that cannot read a watched repository fails the watch on its first poll.
