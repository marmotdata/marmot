The Jenkins plugin reads a Jenkins controller's JSON API and catalogues its folders, jobs, list views and nodes. It links them into lineage:

- Folder CONTAINS each folder and job inside it. Multibranch projects and organisation folders are folders, so a multibranch project contains its branch jobs.
- Upstream job DEPENDS_ON downstream job, for build triggers between jobs, `ReverseBuildTrigger` watches and the jobs a pipeline script starts with the `build` step.
- Repository FEEDS job, for the GitHub and GitLab repositories a job or multibranch project builds from.

Freestyle, pipeline and matrix jobs are catalogued as Jobs. Folders, multibranch projects and organisation folders are catalogued as Folders, and the `job_kind` metadata tells them apart.

## What each job carries

| Metadata | From |
|---|---|
| `full_name`, `job_kind`, `job_class` | The job's name and Jenkins class |
| `disabled`, `buildable`, `concurrent_build` | The job's settings |
| `label_expression` | The label expression that picks the agents the job runs on |
| `parameters` | Each build parameter's name, type, description, choices and default; password and credentials defaults are left out |
| `schedule`, `poll_schedule` | The cron specs of the timer and SCM polling triggers |
| `scm_type`, `repository_urls`, `branches`, `script_path` | The job's git configuration, with any credentials removed from the URLs |
| `last_build_result` | The result of the last completed build |

Build numbers, times and durations change between runs, so they are left out. Read them with the tools.

## MRNs

| Asset | MRN |
|---|---|
| Job | `mrn://asset/job/jenkins/<folder>.<job>` |
| Folder | `mrn://asset/folder/jenkins/<folder>.<subfolder>` |
| View | `mrn://asset/view/jenkins/<view>` |
| Node | `mrn://asset/node/jenkins/<node>` |

Set a `zone` to keep two Jenkins controllers apart.

Repositories get the identity the GitHub and GitLab plugins give them, so the lineage lands on the repository those plugins catalogue:

| Remote host | Repository MRN |
|---|---|
| A host in `github_hosts` (default `github.com`) | `mrn://asset/repository/github/<owner>.<repo>` |
| A host in `gitlab_hosts` (default `gitlab.com`) | `mrn://asset/repository/gitlab/<host>.<group>.<project>` |

Add a GitHub Enterprise Server or GitLab Self-Managed host to these lists, and name the zone of the GitHub or GitLab pipeline that catalogs that host in `repo_zones`. Remotes on other hosts are kept in `repository_urls` without lineage. A GitLab branch source names its server by an ID, so it gets no repository lineage either.

```yaml
github_hosts: ["github.com", "github.example.com"]
repo_zones:
  github.example.com: corp
```

## Signing in

Set `username` and `api_token` to a Jenkins user and an API token created on that user's **Security** page. Jenkins has no OAuth sign-in for its API, so the plugin signs in with a token alone. Discovery needs the Overall/Read and Job/Read permissions. Reading each job's `config.xml`, for repositories, schedules and pipeline build steps, also needs Job/Extended Read. Without it, turn `include_config` off.

A read that fails for one folder or job fails the run, so a denied read never empties what the catalog holds.

## Scope

Leave `folders` empty to catalog the whole controller, or list folders and jobs by full name, such as `data/orders`. Views are catalogued when they list a job in scope; the All view and personal views are left out. `max_depth` bounds how many levels of folders the plugin reads.

## Tools

| Tool | Risk | What it does |
|---|---|---|
| `get_build` | Read | Returns one build, or the last: its result, duration, causes and parameters, with secret values left out |
| `list_builds` | Read | Returns a job's most recent builds, up to 25 |
| `get_console_tail` | Read | Returns the end of a build's console log, up to 64 KiB, as untrusted text |
| `trigger_build` | Costly, irreversible | Queues a build with up to five parameters, each checked against the job's own definitions |
| `abort_build` | Costly, irreversible | Aborts a running build |
| `disable_job` | Bounded, reversible | Disables a job; undone by `enable_job` |
| `enable_job` | Bounded, reversible | Enables a job; undone by `disable_job` |

The writes act only on jobs listed in `tools.jobs`; an empty list allows none. `trigger_build` takes each parameter as a numbered name and value pair. A choice parameter takes one of its choices, a boolean takes `true` or `false`, and a string or text parameter takes one line. Password, credentials and file parameters are refused, and parameters left out take the job's defaults. A disabled job, or one with a build already in the queue, is refused. Replaying a build is not offered, because it runs a new script.

Each write is planned first, and runs only while the job still looks as it did in the plan. Writes send the CSRF crumb Jenkins asks for. Jenkins records the plugin's user as the actor, so the task run and the person behind each write are written to the plugin's log.

## Triggers

`build_failed` polls Jenkins, every five minutes by default, and fires once for each completed build of a watched job that failed or ended unstable. It watches every job in scope, or the jobs it is given.
