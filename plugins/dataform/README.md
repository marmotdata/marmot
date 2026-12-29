The Dataform plugin reads Google Cloud Dataform in one project and region and catalogues each repository, each workflow config, and the tables, views and assertions that each repository's released compilation builds in BigQuery. Tables are linked to the tables their compiled actions depend on, looking through operations that build nothing; each workflow config to the enabled tables and views it runs; and each table to the assertions that test it.

The compilation read for each repository is the current compilation of each release config. A repository with no released compilation falls back to its newest compilation outside a development workspace that compiled without errors.

With the Data Lineage API turned on, the plugin also reads the lineage Google Cloud recorded into and out of every table it catalogues and every source a repository declares, which covers jobs Dataform did not run, such as scheduled queries that read a Dataform table. Each process that made a link is catalogued. Links to anything outside BigQuery, such as Cloud Storage files, are left out.

## Required permissions

Discovery and the read tools need `roles/dataform.viewer` on the project, and the Data Lineage API needs `roles/datalineage.viewer` and the API enabled in the project. The write tools need `roles/dataform.editor`, or a custom role with `dataform.workflowInvocations.create` and `dataform.workflowInvocations.cancel`.

To sign in with Marmot's identity instead of a key, create a Workload Identity Federation provider that trusts your Marmot instance as an OIDC issuer. Grant the pipeline's subject, `pipeline:<name>`, the roles above directly, or `roles/iam.workloadIdentityUser` on a service account for the pipeline to impersonate. The form shows these steps with your pipeline's values filled in.

## Naming

Tables and views get the names the BigQuery plugin gives them, such as `mrn://asset/table/bigquery/<project>.<dataset>.<table>`, so a table Dataform builds and the table BigQuery reports are one asset. Where both describe a table, the BigQuery plugin's description, schema and metadata win, and Dataform adds its own metadata, prefixed `dataform_`, and its tags. Sources a repository declares are not catalogued, but edges from them are sent and resolve once the BigQuery plugin catalogues them.

Repositories and workflow configs are named `<project>.<location>.<repository>`, with the workflow config after it, and assertions `<project>.<dataset>.<name>`.

## Limits

Dataform knows each documented column's description but not its type, so its columns have the type `unknown` until the BigQuery plugin's schema replaces them. Data Lineage keeps BigQuery lineage in the location of the datasets, such as `us` or `eu`, which may differ from the Dataform region. Dataform's API offers no filter by workflow config, so listing a workflow config's invocations, and the running check before a run, read up to 1,000 of the repository's most recent invocations. A read that fails fails the run, so Marmot withdraws nothing it could not read. Dataform has nowhere to record who started or cancelled a run, so the task run, chat turn or MCP call and the person behind each write are written to the plugin's log.
