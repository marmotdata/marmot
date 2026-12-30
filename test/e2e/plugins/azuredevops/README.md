# azuredevops

Runs the azuredevops plugin through Marmot against a WireMock fake of Azure DevOps Services, reached at `dev.azure.com`, `vsrm.dev.azure.com`, `feeds.dev.azure.com` and `login.microsoftonline.com` through the stack's HTTPS proxy. The plugin signs in as a service principal with a client secret; every mapping but the token endpoint matches the bearer token the fake hands out.

The response shapes follow the Azure DevOps REST API 7.1 reference on Microsoft Learn (`learn.microsoft.com/rest/api/azure/devops/<area>/<resource>?view=azure-devops-rest-7.1`) and the models of `github.com/microsoft/azure-devops-go-api/azuredevops/v7`:

| Mapping | Reference |
| --- | --- |
| projects, project, teams | core: Projects - List, Projects - Get (`includeCapabilities`), Teams - Get Teams |
| repositories, items | git: Repositories - List, Items - List (`scopePath`, `recursionLevel`), Items - Get (`includeContent`) |
| definitions | build: Definitions - List (`includeAllProperties`) |
| environments, deployment records | distributedtask: Environments - List, Environmentdeployment Records - List |
| release definitions | release: Definitions - List (`$expand=artifacts,environments`) on `vsrm.dev.azure.com` |
| feeds | artifacts: Feed Management - Get Feeds on `feeds.dev.azure.com`, project and organization scope |
| wikis, pages | wiki: Wikis - List, Pages - Get (`recursionLevel=full`, `includeContent`) |
| pull requests | git: Pull Requests - Get Pull Requests By Project (`searchCriteria.status=active`) |
| access control lists | security: Access Control Lists - Query (`token`, `recurse`), Security Namespaces - Query (GenericRead is 2 in Git Repositories) |
| token | Microsoft identity platform: OAuth 2.0 client credentials grant, `/{tenant}/oauth2/v2.0/token` |

The organization holds two projects. Platform has one repository with a README. Retail has two repositories, a YAML pipeline whose file declares a repository in Platform and one on GitHub, a classic pipeline, an environment it deployed to, a classic release pipeline with a build and a Git artifact, a project feed, a project wiki with a nested page and an active pull request with an active and an inactive label. Retail also has a `payroll` repository that Readers may not read; it must not arrive, and no mapping answers a read inside it. An organization feed sits outside both projects.

`fixture/remove` lists Retail's repositories without dbt-models. `fixture/limit` denies Readers the repository of Retail's wiki, so the wiki goes with its pages. `fixture/break` changes Retail's description, so `E2E_BREAK_FIXTURE=1` must fail the catalog check.
