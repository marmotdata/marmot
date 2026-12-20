The Airbyte plugin reads the Airbyte public API, on Airbyte Cloud or a self-managed Airbyte, and catalogues each workspace, source, destination and connection. It links each connection to the tables it reads and the tables it writes, column by column for streams that sync only selected fields. It reads connection settings only, never the data a connection moves.

## Before you start

Create an application in Airbyte under **Settings > Applications** and give its client ID and secret; the plugin trades them for short-lived access tokens and fetches a new one when one expires. The application acts with the permissions of the user who created it: discovery needs read access to the workspaces it catalogues, and tools that change a connection need workspace editor access. A self-managed Airbyte serves the API at `/api/public/v1` on its own address.

## Naming

Airbyte names need not be unique, so each MRN holds the object's ID, for example `mrn://asset/pipeline/airbyte/<connection-id>`, and the asset's name is its Airbyte name.

Lineage points at the tables the owning plugins catalogue, named the way those plugins name them. Sources link from PostgreSQL, MySQL, SQL Server, ClickHouse, Snowflake and BigQuery tables, MongoDB collections and S3 or GCS buckets. Destinations link to PostgreSQL, Redshift, SQL Server, MySQL, ClickHouse, Snowflake, BigQuery and Unity Catalog tables, and S3, GCS or Azure Blob Storage buckets. Other connectors, such as SaaS APIs, start or end their lineage at the Airbyte source or destination asset.

A destination table's namespace follows the connection's namespace rule (the destination's default, the source's own namespace or the custom format), and its name is the stream name after the connection's prefix. Names pass through Airbyte's identifier rule, where any character other than a letter, digit or underscore becomes an underscore; Snowflake names are upper case, and PostgreSQL, Redshift, MySQL and Unity Catalog names lower case. For databases reached over the network, each edge carries the host and port from the connector's settings, so Marmot can pick the zone that owns that address.

## Limits

A stream that syncs every field gets no column lineage, because the API does not list its fields. A destination connector that names tables another way, such as one with a custom naming setting, gets edges to tables that do not exist. A run fails, and withdraws nothing, when a list cannot be read, a configured workspace is not visible or a connection refers to a source or destination the API did not list.
