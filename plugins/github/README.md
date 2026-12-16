The GitHub plugin catalogues the repositories of a GitHub organisation or user, with their topics as tags and README as documentation, and inside each its branches, open pull requests and open issues, linked by CONTAINS edges. Private, internal and archived repositories are left out unless asked. Owners can be read from CODEOWNERS: the owners of its catch-all `*` rule. Beyond containment the plugin draws no lineage; the plugins for dbt, Airflow or Kubernetes know what reads and writes what.

By default only active branches are catalogued: the default branch, the head of each open pull request from the repository itself, and any branch with a commit in the last `branch_max_age_days`. Up to 1000 branches, pull requests and issues are read per repository, and a rate-limited read, or a GraphQL query GitHub answers with a rate-limit error, is retried after the wait GitHub asks for, up to a minute.

## Required permissions

Use a [fine-grained personal access token](https://docs.github.com/en/authentication/keeping-your-account-and-data-secure/managing-your-personal-access-tokens) or a GitHub App, limited to the repositories you catalogue, with only the repository permissions you use:

| For | Repository permissions |
| --- | --- |
| Discovery, `read_file`, `list_files` | Metadata: read, Contents: read |
| Pull requests and issues in discovery | Pull requests: read, Issues: read |
| `list_pull_requests`, `read_pull_request` | Pull requests: read, Checks: read, Commit statuses: read |
| Pull request tools | Contents: write, Pull requests: write; merging also Checks: read, Commit statuses: read |
| Issue tools | Issues: write |
| Changes to workflows (`tools.allow_ci_changes`) | Workflows: write |

Avoid a classic token: its `repo` scope grants all of this and more, on every repository its user can reach. On GitHub Enterprise Server, set `base_url` to `https://<host>/api/v3`.

## Signing in

**Connect to GitHub.** In the Marmot UI, select **Connect to GitHub** instead of pasting a token. Before each run Marmot swaps the connection for a one-hour token covering only the repositories you can reach yourself. Marmot Cloud connects through the Marmot GitHub App. Self-hosted Marmot connects through a GitHub App your organisation owns: create one from **Settings > Integrations** (Marmot fills in GitHub's form), or enter an existing App's ID, client ID, client secret and private key there. Marmot keeps the key encrypted, so `server.encryption_key` must be set. `marmot ingest` cannot use a connection.

**Sign in as your own GitHub App.** The plugin can mint its own installation tokens, so no long-lived token exists:

1. Create a GitHub App on the organisation (**Settings > Developer settings > GitHub Apps > New GitHub App**). Turn the webhook off; no callback is needed.
2. Grant it the repository permissions above for the features you use.
3. Generate a private key, and install the App on only the repositories to catalogue.
4. Put the `.pem` where the plugin runs, such as a mounted Kubernetes Secret, and set `app_id` and `app_private_key_file`, leaving `token` unset. A rotated key file is picked up without a restart.

With `limit_permissions` on (the default), each token asks for only what the run needs, and the run fails naming any permission the App lacks.

**Installation tokens.** With a connection or any installation token (`ghs_...`), discovery lists the repositories the installation was granted, not everything the owner made public. `repositories`, `topics` and the other filters narrow that list but never widen it. In a connected pipeline, private repositories in the installation are catalogued without `include_private`.

## Tools

The plugin can propose changes through pull requests and issues, and read files and pull requests. Self-hosted, tools run on a runner, a `marmot ingest` process you run with the token, and a change happens only if both of its files allow it. Marmot Cloud can also run them built in, under a policy an admin sets on the Tools page. The pipeline file's `tools` block says which repositories may change, and an empty `repos` allows no writes:

```yaml
name: github-acme
runs:
  - github:
      owner: acme
      tools:
        repos: ["pipelines"]
        branch_prefix: "marmot/"
        allow_approve: false
        allow_merge: false
```

The policy file names each tool the runner serves and how many people must approve it; anything it leaves out is refused:

```bash
marmot ingest -c pipeline.yaml --serve --allow-tools --policy policy.yaml --audit-log audit.jsonl
```

```yaml
sources:
  github-acme:
    tools:
      read_file: {}
      open_pull_request:
        approvals: 1
        params:
          repo: {values: [pipelines]}
      close_pull_request:
        approvals: 0
```

List an undo's inverse tool too if undo should work.

| Tool | Does | Undone by |
| --- | --- | --- |
| `open_pull_request` | Commits up to 10 edits to a new branch and opens a pull request | `close_pull_request` |
| `push_to_pull_request` | Commits edits to one of the plugin's open pull requests | `revert_pull_request_commit` |
| `revert_pull_request_commit` | Adds a commit restoring files a commit on the plugin's branch changed | itself |
| `close_pull_request`, `reopen_pull_request` | Closes or reopens one of the plugin's pull requests | each other |
| `comment_on_pull_request`, `delete_comment` | Comments, or deletes the plugin's own comment | each other |
| `review_pull_request`, `withdraw_review` | Reviews on the commit the plan saw, or withdraws the plugin's review | each other |
| `merge_pull_request` | Merges a pull request whose checks all passed, if `tools.allow_merge` is set | `open_revert_pull_request` |
| `open_revert_pull_request` | Opens a pull request restoring what a merge changed | `close_pull_request` |
| `open_issue`, `close_issue`, `reopen_issue` | Opens an issue once per request or `fingerprint`, or closes or reopens the plugin's own | each other |
| `comment_on_issue`, `delete_issue_comment` | Comments on an issue, or deletes the plugin's own comment | each other |
| `read_file`, `list_files`, `list_pull_requests`, `read_pull_request` | Read only, no approval needed | |

Every write is previewed and runs only if what it acts on is still exactly as previewed. Edits replace text that occurs once in an existing file; the plugin cannot create, delete or rename files. A `fingerprint` names the finding a change fixes, so a finding already proposed returns the open pull request, and one already closed or merged is refused rather than proposed again.

### Safety

- The plugin pushes only to its own branches (`tools.branch_prefix`, never a fork), never force-pushes, never deletes another branch and never touches repository settings.
- Changes to `.github/workflows` and `.github/actions` are refused unless `tools.allow_ci_changes` is set, since a pull request from a branch runs its own workflows with the repository's secrets before anyone reviews it. Workflows still run on the plugin's branches, so keep deployment secrets in [environments](https://docs.github.com/en/actions/deployment/targeting-different-environments/using-environments-for-deployment) that require review.
- `APPROVE` reviews are refused unless `tools.allow_approve` is set. GitHub counts the plugin's approval towards required reviews like a person's, so if branch protection requires review, require it from code owners or a team the token is not in.
- `merge_pull_request` merges only an open, non-draft pull request whose head is the commit the plan saw, every check passed, GitHub reports it clean, and it is from the plugin's own branch unless `tools.merge_any_branch` is set. A head with no checks is refused unless `tools.allow_merge_without_checks` is set. Without branch protection GitHub reports every pull request clean, so that proves little there. Marmot asks two different people to approve a merge, never the person the task runs as.
- File contents, pull request text and diffs are written by anyone who can push, so every read is marked untrusted. Nothing is redacted: a secret committed to a repository is returned like any other text.
