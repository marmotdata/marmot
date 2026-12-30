The GitHub plugin catalogues the repositories of a GitHub organisation or user, with their topics as tags and README as documentation, and inside each its branches, open pull requests and open issues. A repository's owners come from the catch-all rule in its CODEOWNERS file. Beyond containment the plugin draws no lineage; the plugins for dbt, Airflow or Kubernetes know what reads and writes what.

## Required permissions

Use a [fine-grained personal access token](https://docs.github.com/en/authentication/keeping-your-account-and-data-secure/managing-your-personal-access-tokens) or a GitHub App, limited to the repositories you catalogue, with only the repository permissions you use:

- discovery, `read_file` and `list_files` need Metadata: read and Contents: read, and pull requests and issues in discovery need Pull requests: read and Issues: read;
- `list_pull_requests` and `read_pull_request` need Pull requests: read, Checks: read and Commit statuses: read;
- the pull request tools need Contents: write and Pull requests: write, and merging also Checks: read and Commit statuses: read;
- the issue tools, labels and assignees included, need Issues: write, and changes to workflows need Workflows: write;
- `list_workflow_runs`, `get_workflow_run` and the `workflow_run_failed` trigger need Actions: read, and rerunning, cancelling or starting workflow runs needs Actions: read and write;
- the `issue_opened` trigger needs Issues: read, and `pull_request_opened` needs Pull requests: read.

Avoid a classic token: its `repo` scope grants all of this and more, on every repository its user can reach.

## Before you start

**Connect to GitHub** swaps the connection for a one-hour token covering only the repositories you can reach yourself. Marmot Cloud connects through the Marmot GitHub App. Self-hosted Marmot connects through a GitHub App your organisation owns: create one from **Settings > Integrations**, where Marmot fills in GitHub's form, or enter an existing App's ID, client ID, client secret and private key there. Marmot keeps the key encrypted, so `server.encryption_key` must be set. `marmot ingest` cannot use a connection.

To have the plugin sign in as your own GitHub App, so no long-lived token exists:

1. Create a GitHub App on the organisation (**Settings > Developer settings > GitHub Apps > New GitHub App**). Turn the webhook off; no callback is needed.
2. Grant it the repository permissions above for the features you use.
3. Generate a private key, and install the App on only the repositories to catalogue.
4. Put the `.pem` where the plugin runs, such as a mounted Kubernetes Secret, and set the App ID and private key file, leaving the token unset.

A connection made in Marmot's form only reads, whatever the App itself may do. Switch on **Let people and agents read live data through this source** and choose which private repositories tools may read. Tools that make changes and triggers need an access token or the plugin's own App. Signing in as its own App, the plugin asks for Actions only when a workflow run tool or that trigger runs, so an App without it keeps everything else. After adding Actions to an App's permissions, approve the change on each installation.

In a connected pipeline each tool call gets a token of its own, for the one repository it names, which ends with the call. Before a private repository is read, Marmot asks GitHub whether whoever connected can still read it. Two things a connection cannot prevent: GitHub shows a commit to anyone who knows its hash and can read a fork of the same repository, so choosing a private fork can show commits of the others, and text in a file can talk an AI model into reading another repository you chose.

With an installation token, from a connection or an App, discovery lists the repositories the installation was granted, not everything the owner made public. The filters narrow that list but never widen it, and in a connected pipeline private repositories in the installation are catalogued without turning on private repositories.

## Changing files

`open_pull_request` proposes a change to a repository's files and never makes it: it commits to a new branch named after `tools.branch_prefix`, and a person merges. The commit is built on the commit the plan showed, and is refused if the base branch moved since. `undo_pull_request` closes an open pull request, reopens a closed one, and for a merged one opens another that reverts it. Requests with the same fingerprint share one branch, whatever their titles. A revert is refused when it cannot be told which commits a merge added, or when those changed other files than the pull request did.

A pull request from the plugin's branch runs that branch's workflows before anyone reviews them. So a change to anything under `.github`, to an action kept anywhere in the repository, to a codespace's `.devcontainer`, or to the file of another CI system such as `Jenkinsfile` or `.circleci` is refused unless `tools.allow_ci_changes` is on. In a repository that is itself an action, that is what its `action.yml` runs and the directories those files are in, or everything but Markdown and `LICENSE` when it runs from the root and a workflow uses it. Scripts a workflow calls from elsewhere in the repository are not recognised, nor in a repository too large for GitHub to list at once are actions that no workflow uses from it, so keep deployment secrets in [environments](https://docs.github.com/en/actions/deployment/targeting-different-environments/using-environments-for-deployment) that require review.

Text the plugin posts does nothing by itself: @-mentions notify nobody, `Closes #12` closes nothing, and lines such as `/approve` or `atlantis apply` are not commands. Other bots that react to plain words can still read them. A diff too long or with characters that cannot be shown is refused. A file that is binary or above `tools.max_file_bytes` is named in the plan of a revert, not shown. A squash or rebase of more than 100 commits, or a change to a path with characters outside ASCII, has to be reverted manually.

## Other sources in config files

Discovery also looks for other sources to suggest, such as the database a Compose file starts or the cloud a Terraform file uses. It uses Contents: read, which discovery already has. **Look for other sources in config files** (`find_sources`) turns it off. A pipeline whose settings do not name `find_sources`, as those from before it existed, has only its public repositories read. To include private and internal ones, switch the setting off and on, then save. Saving another change to the pipeline leaves it as it was.

It lists each repository's file names, then reads at most ten of these files:

| File | What is kept |
|---|---|
| Compose files | Image names without their tag, and published ports, with the name of the service |
| `dbt_project.yml` | The project's name |
| `profiles.yml` | The adapter, host, account or project, and port |
| Terraform files (`*.tf`) | Provider names and resource types |
| `Chart.yaml` | Names of the charts it depends on |
| `.env.example` and the like | Names of variables such as `SNOWFLAKE_ACCOUNT`; of a database or service URL, only its scheme, such as `postgres://` |
| `package.json`, `requirements.txt`, `pyproject.toml`, `go.mod`, `pom.xml`, `build.gradle`, `Gemfile`, `composer.json`, `Cargo.toml`, `*.csproj` | Names of known database, queue and cloud drivers |

After a run, what the files name and no pipeline reads is under **Found, not connected** in the first step of **Add plugin**. Marmot connects to nothing until you do. A kind of source that is already connected is not suggested, and neither is one that only a driver or a variable's name points to.

Each kept fact is stored in the repository's metadata under `source_clues`, with the file it was seen in. **Anyone who can see the repository in Marmot can see these facts**, also when they cannot open a private repository on GitHub. The plugin drops everything else before anything reaches Marmot, and leaves out any fact that has the look of a key or token.

The plugin never reads `.env`, `.env.local` or another real environment file, Terraform variables or state, key files, files with `secret`, `credential`, `passw` or `private` in their name, symbolic links, files over 128 KB, or folders of tests, examples and installed packages. `read_file` refuses real environment files and key files too, and `read_pull_request` leaves their changes out, but both go by the file's name: a secret in any other file is read. It skips archived repositories and forks.

Files are read again only after a push. To know what it has read, the plugin keeps these facts in a file in its user's cache folder, or in the temporary folder where that is read-only. Switching the setting off removes the file on the next run. A file left behind by changed settings goes after a month. The plugin drops the facts of a changed repository whose files the token may no longer read. A run spends at most a minute on this and stops when less than a fifth of GitHub's rate limit is left; the next run reads the rest.

## Limits

Up to 1000 branches, pull requests and issues are read per repository. During a run, a rate-limited read is retried after the wait GitHub asks for, up to a minute. A read somebody asked for says when to try again instead.

A tool runs only once it is switched on, and a change happens only in the repositories listed under **Repositories** in the pipeline's **Tools** settings (`tools.repos`), which is empty unless you set it. Workflow runs are rerun, cancelled or started only for the workflow files `tools.workflows` lists, and a run has the repository's secrets, so list only workflows an agent may run. The plugin edits existing files only, pushes only to its own branches, never force-pushes and never touches repository settings. GitHub counts an approval from the plugin towards required reviews like a person's, so if branch protection requires review, require it from code owners or a team the token is not in. Without branch protection GitHub reports every pull request cleanly mergeable, so that check proves little there. Nothing the plugin reads is redacted: a secret committed to a repository is returned like any other text.
