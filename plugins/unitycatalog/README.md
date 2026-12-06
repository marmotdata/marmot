The Unity Catalog plugin catalogues the catalogs of a Unity Catalog server with their tables, views, volumes, functions and registered models, through the open-source REST API at `{host}/api/2.1/unity-catalog`. It works against a self-hosted server, Databricks and anything else that serves the same API. Schemas are not assets of their own: every object is named by its three-part `catalog.schema.object` name and hangs off its catalog.

- Each catalog `CONTAINS` every object under it.
- A view gets a `VIEW_OF` edge from each base table its definition reads.
- A table with foreign key constraints gets a `FOREIGN_KEY` edge to each parent table discovered in the same run. The open-source server does not store constraints, so these come from Databricks-compatible servers only.
- A table or volume on cloud object storage gets a `FEEDS` edge from its bucket or container (`s3://`, `gs://`, `abfss://`). The bucket belongs to the S3, GCS or Azure Blob plugin; this plugin only emits the edge.

## Sign in with Marmot's identity

On Databricks, the pipeline can sign in without a token. Marmot swaps the pipeline's identity token for a Databricks token at the workspace's `/oidc/v1/token` endpoint, through a federation policy that trusts Marmot's issuer and the pipeline's subject, with the workspace URL as the audience. Set `client_id` to the application ID of a service principal with a service principal federation policy, or leave it empty for an account-wide policy, and grant that service principal read access to the catalogs.
