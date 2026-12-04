The GitHub plugin catalogues the repositories of a GitHub organisation or user. Each repository becomes an asset with its description, default branch, language, visibility, licence and URL, its topics as tags and, when it has one, its README as documentation. Discovery can be narrowed to named repositories or to those with given topics, and leaves private, internal and archived repositories out unless asked. With a GitHub App installation token, discovery starts from the repositories the installation was granted instead of the owner's (see [Connected pipelines and installation tokens](#connected-pipelines-and-installation-tokens)).

Inside each repository the plugin also catalogues:

| Asset | Name | What it carries |
| --- | --- | --- |
| Branch | `acme/pipelines:main` | Whether it is the default branch, and the commit it points at. Only active branches by default: see `branches` below |
| Pull Request | `acme/pipelines#12` | Open pull requests: title, author, state, head and base branch, draft, labels, assignees and requested reviewers, with the body as documentation. Also the closed and merged ones the plugin opened (from a `tools.branch_prefix` branch in the same repository, never a fork), among the 100 most recently updated, with their state and when they were closed or merged |
| Issue | `acme/pipelines#34` | Open issues only: title, author, labels, assignees and comment count, with the body as documentation |

Each is linked to its repository by a `CONTAINS` edge, and labels become tags. Up to 1000 of each are read per repository. Each kind can be turned off with `include_branches`, `include_pull_requests` or `include_issues`.

A busy repository can have hundreds of branches, most long abandoned, so by default (`branches: active`) only these are catalogued:

- the default branch,
- the head branch of each open pull request from the repository itself (a fork's branch of the same name does not count), even with `include_pull_requests` off,
- any branch whose last commit is within `branch_max_age_days` (30 by default).

Set `branches: all` to catalogue every branch, as before. A branch that stops being active is simply not reported by the next run, and Marmot withdraws the assets a run no longer reports, so it leaves the catalogue on its own; the same goes for a repository that leaves the installation or the filters.

Discovery reads ten repositories per GraphQL query, with four queries in flight, and reads through REST only a list longer than 100 items or a repository a query could not answer. Active branches are the exception: a longer branch list is paged through GraphQL, which gives each branch's last commit date, while REST would need a request per branch. When GraphQL cannot answer, those dates are read through REST, up to 100 per repository, and none at all for a repository nothing was pushed to since the cutoff. An organisation of 150 repositories takes well under a minute. Where the GraphQL API is missing, as on an old GitHub Enterprise Server, every repository is read through REST. A read GitHub turns away for a rate limit is retried after the wait it asks for, up to a minute.

Default owners can be read from CODEOWNERS: the owners of its catch-all `*` rule, which is who GitHub asks to review a file no later rule claims. It is off by default.

Beyond containment, the plugin draws no lineage. A repository that holds a dbt project or a Dockerfile does not say which tables or images it produces, and guessing would put edges in the catalog that nothing checked. The plugins for the systems themselves (dbt, Airflow, Kubernetes) know what reads and writes what.

## Prerequisites

The plugin needs a token. Prefer a [fine-grained personal access token](https://docs.github.com/en/authentication/keeping-your-account-and-data-secure/managing-your-personal-access-tokens) or a GitHub App installation token, limited to the repositories you catalogue, and grant only the permissions for what you use:

| Capability | Repository permissions |
| --- | --- |
| Discovery, `read_file` and `list_files` | Metadata: read, Contents: read |
| Discovery of pull requests and issues | Pull requests: read, Issues: read |
| `list_pull_requests` | Pull requests: read |
| `read_pull_request` | Pull requests: read, Checks: read, Commit statuses: read |
| `open_pull_request`, `push_to_pull_request`, `revert_pull_request_commit`, `open_revert_pull_request` | Contents: write, Pull requests: write |
| `close_pull_request`, `reopen_pull_request` | Pull requests: write |
| `comment_on_pull_request`, `delete_comment` | Pull requests: write |
| `review_pull_request`, `withdraw_review` | Pull requests: write |
| `merge_pull_request` | Contents: write, Pull requests: write, Checks: read, Commit statuses: read |
| `open_issue`, `close_issue`, `reopen_issue`, `comment_on_issue`, `delete_issue_comment` | Issues: write |
| Any of the above with `tools.allow_ci_changes`, or merging a pull request that changes workflows | Workflows: write as well |

A classic token's `repo` scope grants all of this and much more besides, including every repository its user can reach, so avoid it.

:::tip[Authentication]
The token is read from `token` in the config, or from `$GITHUB_TOKEN` in the plugin's environment when `token` is unset. It is sent only to `base_url`, never logged, and never followed across a redirect.

A GitHub App installation token passed as `token` expires after an hour, so whatever starts the plugin must mint a fresh one. A fine-grained token lasts as long as you set. To have the plugin mint its own, see [Sign in as a GitHub App](#sign-in-as-a-github-app-no-personal-token).

In the Marmot UI you can click "Connect to GitHub" instead of pasting a token. Marmot then stores a `connection` in the pipeline and, before each run, swaps it for a token that lasts an hour and covers only the repositories you can access yourself. The connection itself is not a token: the plugin never sends it to GitHub. `marmot ingest` cannot use a connection, so set `token` there.

Marmot Cloud connects through the Marmot GitHub App. Self-hosted Marmot connects through a GitHub App your organisation owns: create one from **Settings → Integrations** (Marmot fills in GitHub's form, so it takes one click), or enter an existing App's ID, client ID, client secret and private key there. Marmot keeps the private key encrypted, so `server.encryption_key` must be set. Marmot Cloud can use your own App the same way.
:::

### Sign in as a GitHub App (no personal token)

Instead of a token, the plugin can sign in as a GitHub App you own and mint its own installation tokens, so no long-lived token exists anywhere. Set `app_id` and `app_private_key_file` and leave `token` unset; setting both is a validation error.

```yaml
owner: "acme"
app_id: "123456"                                  # or the App's client ID, Iv23li...
app_private_key_file: /var/run/secrets/github-app/private-key.pem
# installation_id: 4242                           # optional
```

1. Create a GitHub App on the organisation (Settings, Developer settings, GitHub Apps, New GitHub App). No callback or webhook is needed; turn the webhook off.
2. Grant it these repository permissions, or only the rows of the table above for the features you use:

   | Permission | Access |
   | --- | --- |
   | Metadata | Read |
   | Contents | Read and write |
   | Pull requests | Read and write |
   | Issues | Read and write |
   | Checks | Read |
   | Commit statuses | Read |
   | Workflows | Read and write, only with `tools.allow_ci_changes` |

3. Generate a private key, and install the App on the organisation for only the repositories to catalogue.
4. Put the `.pem` where the plugin runs, for example a Kubernetes Secret mounted as a file. The file is read again whenever it changes, so a rotated key takes effect without a restart.

How the plugin signs in:

- It signs a JWT with the key (RS256, issued 60 seconds in the past, expiring after 9 minutes, issuer `app_id`).
- Without `installation_id` it looks up the App's installation on `owner` (`GET /orgs/{owner}/installation`, then `GET /users/{owner}/installation`) once, and remembers it.
- It exchanges the JWT at `POST /app/installations/{id}/access_tokens` for an installation token, and reuses that token until 5 minutes before it expires. Discovery and tools both use it; the JWT is never sent anywhere else.
- With `limit_permissions` (on by default) each token asks for only what the run needs: discovery asks for Metadata, Contents and, as enabled, Pull requests and Issues, all read; tools ask for read access plus Checks and Commit statuses, and write access to Contents, Pull requests and Issues only when `tools.repos` lists a repository. If the App lacks one of them the run fails and names it; grant it, or turn `limit_permissions` off to take whatever the installation holds.
- The token is an installation's, so discovery lists `GET /installation/repositories` as described below, and `delete_comment` and `delete_issue_comment` accept only comments by the App's own bot, whose slug the plugin reads from `GET /app`. Unlike a connected pipeline, private repositories still need `include_private`.

### Connected pipelines and installation tokens

A GitHub App installation token can read every public repository on GitHub, so listing the owner's repositories with one catalogues whatever the owner made public, not what the installation was granted. When the pipeline is connected (it has a `connection`, and Marmot sets `token`), or the token starts with `ghs_`, as every installation token does, discovery instead lists the repositories the installation was granted, through `GET /installation/repositories`:

- `repositories`, `topics`, `include_archived` and `filter` still narrow that list; they never widen it. A name in `repositories` that the installation was not granted is logged and skipped.
- In a connected pipeline, private and internal repositories in the installation are catalogued without `include_private`: whoever installed the app chose them. With a `ghs_` token alone, `include_private` still decides.
- Reads and tools reach only the installation's repositories, even public ones the token could otherwise read.
- If a connected token cannot list its installation, the run fails. A `ghs_` token that GitHub does not treat as an installation's falls back to listing the owner's repositories, as a personal access token does.

:::tip[GitHub Enterprise Server]
Set `base_url` to `https://<host>/api/v3`. Plain `http` is refused except on a loopback address.
:::

```yaml
owner: "acme"
token: "${GITHUB_TOKEN}"
topics:
  - "data"
include_private: true
include_codeowners: true
tags:
  - "github"
  - "${language}"
```

## Discovery settings

| Setting | Default | What it does |
| --- | --- | --- |
| `owner` | required | The organisation or user whose repositories are catalogued |
| `token` | `$GITHUB_TOKEN` | Fine-grained personal access token or GitHub App installation token |
| `app_id` | unset | Sign in as this GitHub App (its ID or client ID) instead of with `token` |
| `app_private_key_file` | unset | Path to the App's private key, required with `app_id` |
| `installation_id` | the owner's | The App installation to use |
| `limit_permissions` | true | Ask for installation tokens holding only what the run needs |
| `repositories` | all | Only these repositories, by name without the owner |
| `topics` | any | Only repositories with one of these topics |
| `include_private` | false | Include private and internal repositories. Not needed in a connected pipeline, whose installation's private repositories are always included |
| `include_archived` | false | Include archived repositories |
| `include_readme` | true | Attach each repository's README as documentation |
| `include_codeowners` | false | Set owners from CODEOWNERS |
| `include_branches` | true | Catalogue branches |
| `branches` | `active` | `active`: the default branch, open pull request heads and branches with a commit in the last `branch_max_age_days`. `all`: every branch |
| `branch_max_age_days` | 30 | How recent a branch's last commit must be for `active` to keep it, from 1 to 3650 |
| `include_pull_requests` | true | Catalogue open pull requests, and the closed and merged ones the plugin opened |
| `include_issues` | true | Catalogue open issues |
| `base_url` | `https://api.github.com` | The API root; for GitHub Enterprise Server, `https://<host>/api/v3` |

## Tools

Besides discovery, the plugin can propose changes through pull requests and issues. It pushes only to branches it created, never force-pushes, never deletes a branch other than its own, never touches repository settings, and merges only when the runner turns merging on. Every write is previewed first, and runs only if what it acts on is still exactly as previewed.

Tools never run inside Marmot. They run on a [runner](https://marmotdata.io/docs/Configure/serving-plugins/): a `marmot ingest` process you run yourself, with the GitHub token, that connects out to Marmot. Two files you give the runner decide what it may do, and a change happens only if both allow it:

- The pipeline file (`-c pipeline.yaml`) holds the plugin's config, including its `tools` block: which repositories the plugin will change at all, and its limits on each change. See [Which repositories tools may change](#which-repositories-tools-may-change).
- The policy file (`--policy policy.yaml`) lists which reads and tools the runner serves, and how many people must approve each. See [Runner policy](#runner-policy).

Start the runner with both, plus an audit log, which tools require. `MARMOT_HOST` and `MARMOT_API_KEY` are set as for any runner:

```bash
GITHUB_TOKEN=github_pat_... marmot ingest -c pipeline.yaml --serve --allow-tools \
  --policy policy.yaml --audit-log audit.jsonl
```

| Tool | Changes | Undone by |
| --- | --- | --- |
| `open_pull_request` | Creates a branch from `base`, commits up to `tools.max_edits` edits (10 by default) in one commit and opens a pull request, as a draft if `draft` is true. Refused if `base` has moved since the plan | `close_pull_request` |
| `push_to_pull_request` | Commits up to `tools.max_edits` edits, in one commit, to an open pull request from one of the plugin's branches. Refused if the pull request has new commits since the plan | `revert_pull_request_commit` |
| `revert_pull_request_commit` | Adds a commit to one of the plugin's open pull requests restoring the files a commit on its branch changed. Refused if a later commit changed them too | `revert_pull_request_commit`, on the new commit |
| `close_pull_request` | Closes an open pull request from one of the plugin's branches. The branch is kept | `reopen_pull_request` |
| `reopen_pull_request` | Reopens one, if its branch still exists | `close_pull_request` |
| `comment_on_pull_request` | Adds a comment to an open pull request. Refused if the pull request has new commits since the plan | `delete_comment` |
| `delete_comment` | Deletes a comment the plugin posted | `comment_on_pull_request`, as a new comment |
| `review_pull_request` | Submits a review, `COMMENT`, `REQUEST_CHANGES` or, if `tools.allow_approve` is set, `APPROVE`, with a body and up to ten line comments, on the commit the plan saw | `withdraw_review` |
| `withdraw_review` | Dismisses an approval or request for changes the plugin submitted, or posts a comment withdrawing it where GitHub will not dismiss it | `review_pull_request`, as a new review |
| `merge_pull_request` | Merges, squashes or rebases a pull request whose checks all succeeded, if `tools.allow_merge` is set. See [Merging](#merging) | `open_revert_pull_request` |
| `open_revert_pull_request` | Opens a pull request restoring the files a merged pull request changed. Refused if the base changed them since | `close_pull_request` |
| `open_issue` | Opens an issue, once per request or `fingerprint` | `close_issue` |
| `close_issue`, `reopen_issue` | Closes, as not planned, or reopens an issue the plugin opened | each other |
| `comment_on_issue` | Adds a comment to an open issue. Refused if the issue changed since the plan | `delete_issue_comment` |
| `delete_issue_comment` | Deletes an issue comment the plugin posted | `comment_on_issue`, as a new comment |

Each edit replaces text that occurs exactly once in an existing file with new text, and the plan shows the change as a unified diff. An edit may span lines, so a task can insert a block, such as a missing column in a dbt `schema.yml`, by replacing the line it follows with that line and the new ones. Each side of an edit is at most 1 KiB, and may hold line breaks and tabs but no other control character. The plugin cannot create, delete or rename files, and refuses binary files, symbolic links and submodules.

Each request without a `fingerprint` gets a branch of its own, named from `branch` or the title and a hash of the request, so running the same request twice finds its branch and opens nothing. A `fingerprint` (8 to 64 lower-case letters, digits and hyphens) names the finding a change fixes instead: the branch is `<prefix><branch or title>-<fingerprint>`, the same for every request for that finding, whoever asks. If that branch already has an open pull request from the plugin, the plan changes nothing and names it ("already proposed as #N"), and running it returns that pull request. If its pull request was closed without merging, or merged, the request is refused ("already proposed and closed", "already merged"), so a decision someone made is not undone by proposing the change again. If the branch exists with no pull request, the request is refused and the branch left alone.

A pull request is the plugin's own when its branch starts with `tools.branch_prefix` in the same repository; a fork's branch never counts. Commits carry `Marmot-Origin` and `Marmot-Actor` trailers. Pull requests and comments end with a short footer, "Proposed by Marmot" on a pull request and "Posted by Marmot" on a comment, that links to the Marmot instance and, when a task run made the request, to that run. Marmot sets the instance's public root URL in the hidden `marmot_url` setting on every call; it must be an `https` URL with a host and nothing else (no user, query, fragment or path), and any other value is ignored, leaving the footer without links. The footer never shows who asked or anything a person or the agent wrote. The pull request body itself is the agent's: like a task result, a short paragraph on what changes and why, a short list of the changes, and links to the evidence it rests on. A comment also carries a hidden marker, and `delete_comment` deletes only a comment with the marker written by the identity holding the token. With a personal access token, that is the account `GET /user` returns. With a GitHub App installation token, which Marmot sets together with the app's slug in the hidden `app_slug` setting, the comment must be posted through that app by its bot, `<app_slug>[bot]`; a comment by any other app's bot, such as `github-actions[bot]`, is refused. A token with no user of its own and no `app_slug` can delete no comments.

A push, or a revert, goes only to an open pull request whose branch starts with `tools.branch_prefix` in the same repository: never the default branch, a branch someone else made or a fork. The new commit is built on the head the plan saw and the branch is only fast-forwarded, so a push someone makes in between is never overwritten. A revert adds a commit restoring each file's previous contents; history is never rewritten.

Changes to `.github/workflows` and `.github/actions` are refused, in pushes and reverts as well as new pull requests. A pull request from a branch in the repository runs its own version of the workflows, with the repository's secrets, before anyone reviews it, so letting a tool change them would let it change what CI does with those secrets. Set `tools.allow_ci_changes` only if you accept that. Workflows on `pull_request` still run against every branch the plugin creates, and run whatever scripts the branch holds, so keep deployment secrets in [environments](https://docs.github.com/en/tools/deployment/targeting-different-environments/using-environments-for-deployment) that require review.

### Which repositories tools may change

In the runner's pipeline file, list under `tools.repos` each repository the plugin may change, by name without the owner. A write to any repository not listed is refused before the plugin reads it, and an empty list allows no writes at all:

```yaml
name: github-acme
runs:
  - github:
      owner: acme
      tools:
        repos: ["pipelines"]
        branch_prefix: "marmot/"
        max_edits: 10
        max_files: 10
        max_file_bytes: 524288
        allow_ci_changes: false
        allow_approve: false
        allow_merge: false
        merge_any_branch: false
        allow_merge_without_checks: false
```

Here tools may open pull requests in `acme/pipelines` only. If you also set `repositories` to narrow discovery, every repository in `tools.repos` must be in it too. Branch protection on `base` still applies when someone merges.

| Setting | Default | What it does |
| --- | --- | --- |
| `repos` | none | Repositories, by name, tools may change. Empty allows no writes |
| `branch_prefix` | `marmot/` | Prefix of every branch the plugin creates; only pull requests from such a branch are the plugin's own |
| `max_edits` | 10 | Most edits one `open_pull_request` or `push_to_pull_request` makes, from 1 to 10 |
| `max_files` | `max_edits` | Most files one of them changes, from 1 to 10 |
| `max_file_bytes` | 524288 | Largest file an edit may touch, at most 1 MiB |
| `allow_ci_changes` | false | Allow changes to `.github/workflows` and `.github/actions` |
| `allow_approve` | false | Let `review_pull_request` approve. See [Reviews](#reviews) |
| `allow_merge` | false | Turn `merge_pull_request` on. See [Merging](#merging) |
| `merge_any_branch` | false | Let `merge_pull_request` merge any branch of the repository, not only the plugin's own. Forks are never merged |
| `allow_merge_without_checks` | false | Let `merge_pull_request` merge a head with no check runs or commit statuses at all |

### Reviews

`review_pull_request` reviews any open pull request in `tools.repos`, on the commit the plan saw, so a review never lands on code it did not see. Each line comment must be on a line the pull request's diff shows in the new version of the file.

An approval from the plugin's token is an agent's review, not a person's. GitHub counts it towards a protected branch's required reviews all the same, and anyone can then merge on the strength of it, so `APPROVE` is refused unless `tools.allow_approve` is set, and the plan warns every time. Do not rely on it as a human approval: if your branch protection requires review, require it from code owners or a team the token is not in. GitHub never lets a token approve a pull request it opened, so the plugin cannot approve its own changes. The tool is risk 2, so a policy cannot let it run without an approval.

`withdraw_review` dismisses an approval or request for changes the plugin submitted. GitHub cannot dismiss a comment review, and on a protected branch may limit who can dismiss any review, so in those cases it posts a comment withdrawing the review instead; the review itself stays.

### Merging

`merge_pull_request` is off unless `tools.allow_merge` is set. Even then it refuses unless:

- the head commit has at least one check run or commit status, and every one has succeeded (success, neutral or skipped), with none failing or still running,
- the pull request is open and not a draft,
- GitHub reports its merge state as clean, which also means its required checks and reviews are satisfied and it has no conflicts,
- its head is still the commit the plan saw: GitHub is asked to merge only that commit, so a push after the plan fails the merge,
- it is from one of the plugin's own branches, unless `tools.merge_any_branch` is set. A fork's pull request is never merged.

A head with no checks at all is refused unless `tools.allow_merge_without_checks` is set, and the plan then warns that nothing tested it. Without branch protection, as on a private repository on GitHub Free, GitHub reports every pull request clean, so the clean state alone proves nothing there. It is the highest risk class, 3, so Marmot asks two different people to approve it, and never the person the task runs as. Its undo is `open_revert_pull_request`: a new pull request, from a new branch, restoring the files the merge changed to what they were before it, which someone must review and merge. Nothing is force-pushed. If the base has changed those files since the merge, the revert is refused and must be done by hand. A merge or squash commit carries the `Marmot-Origin` and `Marmot-Actor` trailers; GitHub writes its own messages for a rebase.

### Issues

`open_issue` opens an issue with the same footer as a pull request and a hidden key: the `fingerprint` when given, otherwise a hash of the request. Before opening one it reads the 300 most recent issues the token's identity opened; if one carries the key and is open, the plan changes nothing and names it ("already reported as #N"), and if it was closed the request is refused, so a decision someone made is not undone by reporting it again. Like comments, an issue is the plugin's only when its author is the token's identity: the token's user, or `<app_slug>[bot]` for a GitHub App. `close_issue`, `reopen_issue` and `delete_issue_comment` act only on the plugin's own, and the issue tools refuse pull requests, which have their own.

### Reads

Four tools only read, so a task can look before it proposes a change. They need no plan and no approval, but the runner's policy must still name each one. They reach only the repositories discovery would catalogue and need no entry in `tools.repos`.

| Read | Returns |
| --- | --- |
| `read_file` | Up to 64 KiB of a text file at a branch, tag or commit, with its blob id and size. Binary files are reported, not returned |
| `list_files` | Up to 500 file paths and sizes under a directory, recursively |
| `list_pull_requests` | Up to 50 of the most recently updated open or closed pull requests, with branches, head commit, author and whether the plugin opened them |
| `read_pull_request` | One pull request: title, body (up to 16 KiB), state, branches, mergeable state, the patch of each file it changes (up to 100 files, each patch cut at 16 KiB; binary files and diffs too large for GitHub are listed without one) and every check run and commit status on its head commit, with names, results and links |

File contents, pull request titles, bodies and diffs are written by whoever can push or open a pull request, so every read is marked untrusted. Nothing is redacted: a secret committed to a repository is returned like any other text.

### Runner policy

The policy is a separate file the runner reads with `--policy`. It lists, under the pipeline's name (`github-acme` in the pipeline file above), each read and tool the runner serves; anything it leaves out is refused, whatever Marmot asks. For each tool it sets how many people must approve a change and, under `params`, which values a change may use. An undo runs the inverse tool, so list that too if undo should work:

```yaml
approvals:
  trust: marmot
  max_age: 15m
sources:
  github-acme:
    query: false
    origins: ["task_run:*"]
    tools:
      read_file: {}
      list_files: {}
      list_pull_requests: {}
      open_pull_request:
        approvals: 1
        params:
          repo: {values: [pipelines]}
          base: {values: [main]}
      comment_on_pull_request:
        approvals: 1
      close_pull_request:
        approvals: 0
      delete_comment:
        approvals: 0
```

This runner lets tasks read files and pull requests, open a pull request against `main` of `pipelines` and comment with 1 approval, and close what they opened or delete what they wrote with none. To let a task merge, list `merge_pull_request` with `approvals: 2`, and `open_revert_pull_request` so the merge can be undone, as well as setting `tools.allow_merge`.

## Triggers

The plugin has none. Webhooks would need an endpoint GitHub can reach, which a runner usually is not.
