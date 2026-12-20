The Azure DevOps plugin catalogues the projects of an Azure DevOps Services organization. Inside each project it finds the Git repositories, with each README as documentation, the YAML and classic build pipelines, the environments, the wikis and their pages, and the active pull requests. When asked, it also catalogues classic release pipelines and Azure Artifacts feeds. Repositories are `Repository` assets, the type the GitHub and GitLab plugins use, so one search finds code wherever it lives.

Each project CONTAINS what is in it, each repository its pull requests and each wiki its pages. Pipelines get lineage too:

| Edge | From |
| --- | --- |
| repository FEEDS pipeline | The repository the pipeline builds, in Azure Repos or on GitHub |
| repository DEPENDS_ON pipeline | Each repository the YAML file declares under `resources.repositories` |
| pipeline PRODUCES environment | Each pipeline among the environment's 100 most recent deployments |
| pipeline FEEDS release pipeline | Each build artifact of a classic release pipeline |
| repository FEEDS release pipeline | Each Git artifact of a classic release pipeline |

A GitHub repository is named as the GitHub plugin names it without a zone, `mrn://asset/repository/github/<owner>.<repo>`. An Azure Repos repository in a project the run does not catalogue gets no edge. Templates a YAML file extends or includes are not read, so repositories only a template declares are not linked.

The default team of each project becomes its owner, and every team name is listed in its `teams` metadata. Active pull request labels become tags.

## MRNs

| Asset | MRN |
| --- | --- |
| Project | `mrn://asset/project/azure-devops/<organization>.<project>` |
| Repository | `mrn://asset/repository/azure-devops/<organization>.<project>.<repository>` |
| Pipeline | `mrn://asset/pipeline/azure-devops/<organization>.<project>.<pipeline id>` |
| Release pipeline | `mrn://asset/release-pipeline/azure-devops/<organization>.<project>.<definition id>` |
| Environment | `mrn://asset/environment/azure-devops/<organization>.<project>.<environment>` |
| Feed | `mrn://asset/feed/azure-devops/<organization>.<project>.<feed>`, or `<organization>.<feed>` for an organization feed |
| Wiki | `mrn://asset/wiki/azure-devops/<organization>.<project>.<wiki>` |
| Wiki page | `mrn://asset/page/azure-devops/<organization>.<project>.<wiki>.<page id>` |
| Pull request | `mrn://asset/pull-request/azure-devops/<organization>.<project>.<repository>.<id>` |

A zone, when set, follows the provider (`azure-devops@<zone>`). A repository renamed in Azure DevOps is catalogued as a new asset, and the old one is withdrawn.

## Signing in

**Connect to Azure DevOps.** On a Marmot with an Azure DevOps connection, select **Connect to Azure DevOps** to sign in with your Microsoft Entra account instead of pasting a token. Before each run Marmot swaps the connection for a short-lived Entra ID access token. `marmot ingest` cannot use a connection.

**Personal access token.** Set `token`, or leave it empty and set `AZURE_DEVOPS_EXT_PAT` where the pipeline runs. Give the token only the scopes you use:

| For | Scope |
| --- | --- |
| Projects, teams | Project and Team: Read |
| Repositories, READMEs, pull requests, `read_file`, `read_pull_request` | Code: Read |
| Pipelines, environments, `get_pipeline_run`, `list_pipeline_runs` | Build: Read, Environment: Read and manage |
| Release pipelines (`include_releases`) | Release: Read |
| Feeds (`include_feeds`) | Packaging: Read |
| Wikis | Wiki: Read |
| `read_work_item`, `item_tagged` | Work Items: Read |
| Pull request tools | Code: Read and write |
| Work item tag tools | Work Items: Read and write |
| `run_pipeline`, `cancel_pipeline_run` | Build: Read and execute |

Azure DevOps has no read-only scope for environment deployment records, so turn off `include_environments` if the token must not hold Environment: Read and manage.

**Service principal.** Set `tenant_id`, `client_id` and `client_secret` of an Entra app registration. Add the service principal to the organization in **Organization settings > Users** and grant it access to the projects.

**Marmot's identity.** Set `tenant_id` and `client_id` with no secret. Add a federated credential to the app registration or user-assigned managed identity that trusts the Marmot issuer and the pipeline's subject; Marmot shows both when you choose this sign-in. The identity is added to the organization like a service principal.

## Limits

Up to 200 pages are catalogued per wiki, depth first in the order the wiki shows them; `max_wiki_pages` raises that to 2000. Environment lineage comes from the 100 most recent deployment records, so a pipeline that has not deployed to an environment for a long time loses its edge. A rate-limited request is retried after `Retry-After`, up to a minute. Azure DevOps Server is not supported: the plugin talks to `dev.azure.com` only.

## Tools

The plugin can propose changes through pull requests, comment on them, tag work items and run pipelines. Self-hosted, tools run on a runner, a `marmot ingest` process you run with the credential, and a change happens only if both of its files allow it. The pipeline file's `tools` block says what may change, and each empty list allows nothing:

```yaml
name: azure-devops-contoso
runs:
  - azuredevops:
      organization: contoso
      tools:
        repos: ["Retail/orders-service"]
        projects: ["Retail"]
        pipelines: ["Retail/7"]
        branch_prefix: "marmot/"
```

The policy file names each tool the runner serves and how many people must approve it; anything it leaves out is refused:

```bash
marmot ingest -c pipeline.yaml --serve --allow-tools --policy policy.yaml --audit-log audit.jsonl
```

```yaml
sources:
  azure-devops-contoso:
    tools:
      read_file: {}
      open_pull_request:
        approvals: 1
      abandon_pull_request:
        approvals: 0
```

List an undo's inverse tool too if undo should work.

| Tool | Does | Undone by |
| --- | --- | --- |
| `open_pull_request` | Commits up to 10 edits to a new branch and opens a pull request | `abandon_pull_request` |
| `abandon_pull_request`, `reactivate_pull_request` | Abandons or reactivates one of the plugin's pull requests | each other |
| `comment_on_pull_request`, `delete_comment` | Comments, or deletes the plugin's own comment | each other |
| `add_work_item_tag`, `remove_work_item_tag` | Adds or removes a work item tag, if the work item is still at the planned revision | each other |
| `run_pipeline` | Queues one run of an allowed YAML pipeline, with checked template parameters | |
| `cancel_pipeline_run` | Cancels a queued or running run of an allowed pipeline | |
| `read_file`, `read_pull_request`, `read_work_item`, `get_pipeline_run`, `list_pipeline_runs` | Read only, no approval needed | |

Every write is previewed and runs only if what it acts on is still exactly as previewed. Edits replace text that occurs once in an existing file; the plugin cannot create, delete or rename files. A `fingerprint` names the finding a change fixes, so a finding already proposed returns the active pull request, and one already abandoned or completed is refused rather than proposed again.

`run_pipeline` takes up to five template parameters, by name. Each must be a `string`, `number` or `boolean` parameter the pipeline's YAML file declares on the branch being run, with a value of that type among its allowed `values`; a parameter with no default must be given. A pipeline already queued or running, or one that is paused or disabled, is refused.

### Safety

- The plugin pushes only to new branches under `tools.branch_prefix`, never force-pushes, never completes a pull request and never changes pipeline definitions or project settings. It abandons and reactivates only pull requests from its own branches.
- Changes to a pipeline's YAML file, or to any YAML file with a pipeline's top-level keys such as `steps`, `jobs`, `stages` or `extends`, are refused unless `tools.allow_ci_changes` is set. A validation build of the new branch runs that YAML with the pipeline's secrets before anyone reviews it. Keep deployment secrets behind environment approvals.
- `delete_comment` deletes only a comment that carries the plugin's marker and was written by the identity the plugin signs in as.
- `run_pipeline` executes whatever the pipeline does, deployments included, so allow only pipelines that are safe to run on request.
- File contents, pull request text, work item fields and run errors are written by anyone with access, so every read is marked untrusted. Nothing is redacted: a secret committed to a repository is returned like any other text.

## Triggers

| Trigger | Fires |
| --- | --- |
| `pipeline_run_failed` | Once for each run that finishes failed, in the `projects` and `pipelines` given; the first poll reports failures from the last `lookback_minutes` |
| `item_tagged` | Once when a work item gets the `tag`, or an active pull request a label of that name; removing it lets it fire again |

Both poll every `interval_minutes`, 5 by default, and only read.
