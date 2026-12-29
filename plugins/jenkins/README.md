The Jenkins plugin catalogues a Jenkins controller's folders, jobs, list views and nodes. Freestyle, pipeline and matrix jobs are catalogued as jobs; folders, multibranch projects and organisation folders as folders, so a multibranch project contains its branch jobs. It draws lineage from each folder to what is inside it, from an upstream job to the jobs it starts (build triggers, `ReverseBuildTrigger` watches and the pipeline `build` step), and from each GitHub or GitLab repository to the jobs that build from it. Build numbers, times and durations change between runs, so they are left out of the catalog; the tools read them.

## Required permissions

Create an API token on the **Security** page of the Jenkins user the plugin signs in as. Discovery needs the Overall/Read and Job/Read permissions. Reading each job's `config.xml`, for repositories, schedules and pipeline build steps, also needs Job/Extended Read; without it, turn job configuration off. The write tools need Job/Build, Job/Cancel and Job/Configure on the jobs they act on. Writes send the CSRF crumb Jenkins asks for, and Jenkins records the plugin's user as the actor, so the task run, chat turn or MCP call and the person behind each write are also written to the plugin's log.

## Naming

Jobs and folders are named by their full name, with folders separated by dots. Set a zone to keep two Jenkins controllers apart.

Repositories get the identity the GitHub and GitLab plugins give them, so the lineage lands on the repository those plugins catalogue. Add a GitHub Enterprise Server or GitLab Self-Managed host to the GitHub or GitLab hosts, and name the zone of the pipeline that catalogues that host in repository zones. Remotes on other hosts are kept in metadata without lineage, and a GitLab branch source names its server by an ID, so it gets no repository lineage either.

## What is read

Password and credentials parameter defaults are left out, and credentials are removed from repository URLs. A read that fails for one folder or job fails the run, so a denied read never empties the catalog. Replaying a build is not offered as a tool, because it runs a new script.
