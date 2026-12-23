The BigQuery plugin catalogues the datasets, tables, views and external tables in a Google Cloud project, with their schemas, row counts and sizes. Each dataset contains its tables, and each view's SQL is parsed into lineage, down to columns, from the tables it reads. With job lineage on, the query jobs in `INFORMATION_SCHEMA.JOBS` over the lookback add a FEEDS edge from each table a job read to the table it wrote.

Each table's metadata lists its foreign keys under `foreign_keys`: the columns of each key, and the table and columns it references, with the project when it is another one. A table with more than 50 keys lists the first 50 by name and gives the total as `foreign_key_count`. BigQuery does not enforce these keys, but they say how the tables join.

## Required permissions

Grant `roles/bigquery.metadataViewer` on the project, or these permissions:

- `bigquery.datasets.get`
- `bigquery.tables.get`
- `bigquery.tables.list`

The other features need more:

- Job lineage, the table query history tool and the job failure trigger read every user's jobs, which needs `roles/bigquery.resourceViewer` on the project. Job lineage and the query history also run a query, which needs `roles/bigquery.jobUser`.
- Previews read rows: `roles/bigquery.dataViewer` on the datasets. A view or external table is previewed with a query, which also needs `roles/bigquery.jobUser`.
- The write tools change only the datasets listed under **Datasets** in the pipeline's **Tools** settings (`tools.datasets`), which is empty unless you set it. Setting a table's expiration and refreshing a materialized view need `roles/bigquery.dataEditor` on those datasets, and a refresh also needs `roles/bigquery.jobUser`. Cancelling another user's job needs `bigquery.jobs.update` on the project, which `roles/bigquery.admin` grants.

An unreachable API fails the run within 30 seconds. A dataset list, table list or dataset or table metadata read that fails also fails the run, so Marmot withdraws nothing it could not read; a dataset or table deleted while the run reads it is left out. With job lineage on, a region whose job history cannot be read fails the run too.

## Sign in with Marmot's identity

Instead of a service account key, the pipeline can sign in through a Workload Identity Federation provider that trusts your Marmot instance as an OIDC issuer. Grant the pipeline's subject, `pipeline:<name>`, the role above directly, or `roles/iam.workloadIdentityUser` on a service account for the pipeline to impersonate. The Connect step shows these steps with your pipeline's values filled in.

## Data queries

Marmot can run read-only queries against this source. Every statement is first checked with a BigQuery dry run, which is free and has no side effects: anything that is not a plain `SELECT`, including scripts, DDL, DML and `EXPORT DATA`, is refused before it reaches a real job. The dry run also maps the tables and views a statement reads to the catalogued assets, so grants on those assets apply to the query. A statement that calls `EXTERNAL_QUERY` needs a grant on the whole source, since the external database's tables never appear in the plan.

BigQuery has no read-only session, so the real boundary is the service account's IAM: grant it `roles/bigquery.dataViewer` on the datasets it may query and `roles/bigquery.jobUser` on the billing project, and nothing more.

Every query the plugin runs, whether a data query, a preview, job lineage or a refresh, is capped at `max_bytes_billed`, 10 GiB by default; a value of 0 also means 10 GiB. A data query whose dry run already estimates more is refused before it runs.
