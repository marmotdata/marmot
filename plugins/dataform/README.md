The Dataform plugin reads Google Cloud Dataform in one project and region and catalogues each repository, each workflow config, and the tables, views and assertions that each repository's released compilation builds in BigQuery. It links them into lineage:

- Upstream table DEPENDS_ON table, for each dependency a compiled action declares. Operations that build nothing are looked through, so a table that depends on an operation depends on what the operation reads.
- Workflow config PRODUCES table, for each enabled table or view the workflow config runs: every action when it names no targets or tags, otherwise the targets and tags it names, with their dependencies or dependents when it includes them.
- Table DEPENDS_ON assertion, for the table each assertion tests: the table an assertion was generated from, otherwise the tables its query reads.
- Repository CONTAINS workflow config and assertion.

The compilation read for each repository is the current compilation of each release config. A repository with no released compilation falls back to its newest compilation outside a development workspace that compiled without errors.

## MRNs

| Asset | MRN |
|---|---|
| Repository | `mrn://asset/repository/dataform/<project>.<location>.<repository>` |
| Workflow config | `mrn://asset/workflow/dataform/<project>.<location>.<repository>.<workflow-config>` |
| Assertion | `mrn://asset/assertion/dataform/<project>.<dataset>.<name>` |
| Table, incremental table, materialized view, operations with output | `mrn://asset/table/bigquery/<project>.<dataset>.<table>` |
| View | `mrn://asset/view/bigquery/<project>.<dataset>.<view>` |
| Data Lineage process | `mrn://asset/process/data-lineage/<project>.<location>.<process>` |

Tables and views get the MRN the BigQuery plugin gives them, so a table Dataform builds and the table BigQuery reports are one asset. Dataform federates: where both describe a table, the BigQuery plugin's description, schema and metadata win, and Dataform adds its own metadata, prefixed `dataform_`, and its tags. When the BigQuery pipeline has a zone, set `bigquery_zone` to it.

Sources a repository declares are not catalogued, since they belong to BigQuery, but edges from them are sent, and resolve once the BigQuery plugin catalogues them.

## Columns

Dataform knows the description of each column a table documents, but not its type, so the columns it sends have the type `unknown`. Where the BigQuery plugin also describes the table, its schema wins. Turn `include_columns` off to send no columns.

## Data Lineage API

With `use_data_lineage_api` on, the plugin also reads the lineage that Google Cloud's Data Lineage API recorded into and out of every table it catalogues, and into every source a repository declares. This covers jobs Dataform did not run, such as scheduled queries that read a Dataform table. Each BigQuery link becomes a table DEPENDS_ON edge with the process that made it as its job, and each such process is catalogued. Links to anything outside BigQuery, such as Cloud Storage files, are left out.

Data Lineage keeps BigQuery lineage in the location of the datasets, such as `us` or `eu`, so set `lineage_location` when it differs from the Dataform region. The plugin reads at most `max_lineage_links` links in one run, 1000 by default, and logs a warning when it stops early. The Data Lineage API must be enabled in the project.

## Required permissions

Discovery and the read tools need `roles/dataform.viewer` on the project. The Data Lineage API needs `roles/datalineage.viewer`. The write tools need `roles/dataform.editor`, or a custom role with `dataform.workflowInvocations.create` and `dataform.workflowInvocations.cancel`.

A repository, release config, workflow config or compilation result read that fails fails the run, as does a failed Data Lineage read, so Marmot withdraws nothing it could not read.

## Signing in

Set a service account key as `credentials.credentials_json` or `credentials.credentials_file`, or leave both empty to use Application Default Credentials. Instead of a key, the pipeline can sign in through a Workload Identity Federation provider that trusts your Marmot instance as an OIDC issuer: set `credentials.workload_identity_provider`, and grant the pipeline's subject, `pipeline:<name>`, the roles above directly, or `roles/iam.workloadIdentityUser` on a service account for the pipeline to impersonate, named in `credentials.service_account`. The Connect step shows these steps with your pipeline's values filled in.

## Tools

| Tool | Risk | What it does |
|---|---|---|
| `get_workflow_invocation` | Read | Returns an invocation's state, timing, workflow config and compilation result |
| `list_workflow_invocations` | Read | Returns a workflow config's most recent invocations, newest first |
| `get_invocation_actions` | Read | Returns how many of an invocation's actions are in each state, and each failed action with its reason and BigQuery job |
| `run_workflow_config` | Costly, irreversible | Starts an invocation of a workflow config on its release config's current compilation; refused while one is running or when nothing is released |
| `cancel_workflow_invocation` | Costly, irreversible | Cancels a running invocation of a workflow config; finished actions keep what they wrote |

The write tools act only on the workflow configs listed in `tools.workflow_configs`, as `<repository>/<workflow-config>`; with the list empty they do nothing. Each write is planned first and runs only while the workflow config or invocation still looks as it did in the plan. Dataform has nowhere to record who started or cancelled a run, so the task run and the person behind each write are written to the plugin's log.

Dataform's API offers no filter by workflow config, so `list_workflow_invocations` and the running check before `run_workflow_config` read up to 1,000 of the repository's most recent invocations.

## Triggers

`workflow_invocation_failed` polls Dataform, every five minutes by default, and fires once for each workflow invocation that ended in failure within the last hour, or within `lookback_hours`. It can be limited to some repositories and workflow configs. The event names the invocation and carries the first failed action and Dataform's reason as untrusted detail.
