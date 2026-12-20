The Spanner plugin catalogues Google Cloud Spanner: the instances in a project, their GoogleSQL and PostgreSQL-dialect databases, and each database's tables, views, change streams and sequences, read from `INFORMATION_SCHEMA` in a read-only transaction. An interleaved table depends on its parent, a table with a foreign key links to each table it references, and each table a change stream watches feeds the stream. Spanner does not record which tables a view reads, so views have no lineage. Sizes, row counts and query statistics are not read.

## Required permissions

Grant the identity Marmot uses `roles/spanner.viewer` on the project, to list instances and databases, and `roles/spanner.databaseReader` on each database, to read its schema, preview tables and answer data queries. With fine-grained access control, `INFORMATION_SCHEMA` shows only what the database role may see, so set `database_role` to a role that sees everything you want catalogued.

The tools that list operations and backups also need `spanner.databaseOperations.list` and `spanner.backups.list`. Backing up a database needs `roles/spanner.backupWriter` on the instance, and only the databases named in `tools.backup_databases` as `<instance>/<database>` can be backed up. Each backup is billed as backup storage until Spanner deletes it at its expiry.

## Sign in with Marmot's identity

Choose **Marmot's identity** when adding the source to sign in without a service account key. Create a Workload Identity Federation provider that trusts your Marmot instance as an OIDC issuer, then grant the pipeline's subject, `pipeline:<name>`, the roles above directly, or `roles/iam.workloadIdentityUser` on a service account that holds them. The form shows these steps with your pipeline's values filled in, and Marmot mints a short-lived token for each run.

## Data queries

Queries run against one database, `query_instance` and `query_database`, which default to the only instance and database the pipeline lists. A query must be a single `SELECT` or `WITH` statement and runs in a read-only transaction, in which Spanner refuses any change. Marmot learns which tables a query reads from the query plan Spanner returns; when the plan names a scan the plugin does not recognise, Marmot requires access to the whole source.

## Emulator

Set `emulator_host` to the gRPC address of a Spanner emulator, such as `localhost:9010`, to connect without TLS or credentials. The emulator returns no query plans, so every query against it requires access to the whole source, and it has no backups or operations for the tools to read. The Spanner client also honours `SPANNER_EMULATOR_HOST`, which sends every Spanner pipeline in that Marmot to the emulator.
