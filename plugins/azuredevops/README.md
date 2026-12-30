The Azure DevOps plugin catalogues the projects of an Azure DevOps Services organization: the Git repositories, with each README as documentation, YAML and classic build pipelines, environments, wikis and their pages, active pull requests and, when asked, classic release pipelines and Azure Artifacts feeds. Repositories are `Repository` assets, the type the GitHub and GitLab plugins use, so one search finds code wherever it lives. Each project's default team becomes its owner, and active pull request labels become tags.

Each project contains what is in it, each repository its pull requests and each wiki its pages. A repository feeds the pipelines that build it, and the repositories a YAML file declares under `resources.repositories` are linked to the pipeline too. A pipeline produces the environments it recently deployed to, and the build and Git artifacts of a classic release pipeline feed it.

## Required permissions

Give a personal access token only the scopes you use:

| For | Scope |
| --- | --- |
| Projects and teams | Project and Team: Read |
| Repositories, READMEs, pull requests and the code read tools | Code: Read |
| Pipelines, environments and the run read tools | Build: Read, Environment: Read and manage |
| Release pipelines and feeds | Release: Read, Packaging: Read |
| Wikis | Wiki: Read |
| Reading work items and the tag trigger | Work Items: Read |
| Pull request and work item tag tools | Code: Read and write, Work Items: Read and write |
| Running and cancelling pipelines | Build: Read and execute |

Azure DevOps has no read-only scope for environment deployment records, so turn off environments if the token must not hold Environment: Read and manage.

A service principal, or a managed identity signing in with Marmot's identity, must be added to the organization in **Organization settings > Users** and granted access to the projects. For Marmot's identity, add a federated credential to the app registration or managed identity that trusts the Marmot issuer and the pipeline's subject; Marmot shows both when you choose that sign-in. **Connect to Azure DevOps** works only on a Marmot with an Azure DevOps connection, and `marmot ingest` cannot use it.

## Content only some may see

Everyone who can view assets in Marmot sees what the plugin catalogues, so a repository or wiki that only some of its project's people may read is left out with what is in it, and a line in the run says how many were. A pipeline that builds such a repository stays, without the repository's name, branch and YAML resources. Something limited later leaves the catalog with the next run, and what people wrote on it in Marmot is put away and comes back with it. The code read tools and the pull request trigger leave out the same.

A repository counts as limited when its own permissions deny reading to someone, or when it inherits nothing and someone who may read the project's other repositories isn't let in. The plugin leaves out no project for being private, but search and assistants read the READMEs and wiki pages only of projects that are visible to the whole organization: name in `projects` only those that everyone may see. Nor does it look at the area paths that may limit work items. To take in what is limited, turn on `include_limited`; a repository named in `tools.repos` opens in the read tools without it.

This takes one more request for each project in a run, and one for each code read or pull request poll. Azure DevOps doesn't document which permission shows these access lists. Where it doesn't show them, repositories and wikis are catalogued and their texts stored as usual, but search and assistants don't read the texts, and `text_closed_reason` in the metadata of each repository and page says why. The tools and triggers work with them too. To open the texts, use an account that sees only what everyone may and turn on `include_limited`.

## Naming

Names follow `<organization>.<project>.<name>`, with pipelines and release pipelines by ID and pull requests as `<repository>.<id>`; an organization feed has no project. A repository renamed in Azure DevOps is catalogued as a new asset, and the old one is withdrawn. A GitHub repository a pipeline builds is named as the GitHub plugin names it without a zone, `mrn://asset/repository/github/<owner>.<repo>`.

## Limits

Azure DevOps Server is not supported: the plugin talks to `dev.azure.com` only. Templates a YAML file extends or includes are not read, so repositories only a template declares are not linked, and an Azure Repos repository in a project the run does not catalogue gets no edge. Environment lineage comes from the 100 most recent deployment records, so a pipeline that has not deployed to an environment for a long time loses its edge.

Pull request tools push only to new branches under the branch prefix, never force-push, never complete a pull request and never change pipeline definitions or project settings. File contents, pull request text, work item fields and run errors are written by anyone with access, so every read is marked untrusted, and nothing is redacted: a secret committed to a repository is returned like any other text.
