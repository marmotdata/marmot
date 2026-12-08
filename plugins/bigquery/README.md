The BigQuery plugin catalogues the datasets, tables, views and external tables in a Google Cloud project, with their schemas, row counts and sizes. Each dataset contains its tables, and each view's SQL is parsed into lineage, down to columns, from the tables it reads.

## Required permissions

Grant `roles/bigquery.metadataViewer` on the project, or these permissions:

- `bigquery.datasets.get`
- `bigquery.tables.get`
- `bigquery.tables.list`

An unreachable API fails the run within 30 seconds. A dataset list, table list or dataset or table metadata read that fails also fails the run, so Marmot withdraws nothing it could not read; a dataset or table deleted while the run reads it is left out.

## Sign in with Marmot's identity

Instead of a service account key, the pipeline can sign in through a Workload Identity Federation provider that trusts your Marmot instance as an OIDC issuer. Grant the pipeline's subject, `pipeline:<name>`, the role above directly, or `roles/iam.workloadIdentityUser` on a service account for the pipeline to impersonate. The Connect step shows these steps with your pipeline's values filled in.

## Data queries

Marmot can run read-only queries against this source. Every statement is first checked with a BigQuery dry run, which is free and has no side effects: anything that is not a plain `SELECT`, including scripts, DDL, DML and `EXPORT DATA`, is refused before it reaches a real job. The dry run also maps the tables and views a statement reads to the catalogued assets, so grants on those assets apply to the query. A statement that calls `EXTERNAL_QUERY` needs a grant on the whole source, since the external database's tables never appear in the plan.

BigQuery has no read-only session, so the real boundary is the service account's IAM: grant it `roles/bigquery.dataViewer` on the datasets it may query and `roles/bigquery.jobUser` on the billing project, and nothing more. Each query is also capped at `max_bytes_billed`, 10 GiB by default.
