The Airbyte plugin reads the Airbyte public API, on Airbyte Cloud or a self-managed Airbyte, and catalogues each workspace, source, destination and connection. It links each connection to the tables it reads and the tables it writes, column by column for streams that sync only selected fields.

| Asset | Type | MRN |
| --- | --- | --- |
| Workspace | `Workspace` | `mrn://asset/workspace/airbyte/<workspace-id>` |
| Source | `Source` | `mrn://asset/source/airbyte/<source-id>` |
| Destination | `Destination` | `mrn://asset/destination/airbyte/<destination-id>` |
| Connection | `Pipeline` | `mrn://asset/pipeline/airbyte/<connection-id>` |

Airbyte names need not be unique, so each MRN holds the object's ID and the asset's name is its Airbyte name. A connection's metadata holds its status, schedule, namespace rule, prefix and every stream with its sync mode, cursor, primary key, selected fields and mappers.

## Lineage

- A workspace CONTAINS its sources, destinations and connections.
- A source FEEDS each of its connections, and each connection PRODUCES into its destination.
- Each stream's table in the source FEEDS the connection, and the connection PRODUCES the stream's table in the destination.
- For a stream that syncs selected fields, the source table also has a DEPENDS_ON edge to the destination table with column lineage and the connection as its job. Renaming, hashing, encryption and field filtering mappers are applied to the column names. A stream that syncs every field gets no column lineage, because the API does not list its fields.

Tables are never created here: the edges point at the assets the owning plugins create, named the way those plugins name them.

| Source type | Object |
| --- | --- |
| `postgres` | PostgreSQL table `<database>.<schema>.<table>` |
| `mysql` | MySQL table `<database>.<table>` |
| `mssql` | SQL Server table `<database>.<schema>.<table>` |
| `clickhouse` | ClickHouse table `<database>.<table>` |
| `snowflake` | Snowflake table `<database>.<schema>.<table>` |
| `bigquery` | BigQuery table `<project>.<dataset>.<table>` |
| `mongodb-v2` | MongoDB collection `<database>.<collection>` |
| `s3`, `gcs` | The S3 or GCS bucket |

| Destination type | Object |
| --- | --- |
| `postgres` | PostgreSQL table `<database>.<namespace>.<table>` |
| `redshift` | Redshift table `<database>.<namespace>.<table>` |
| `mssql`, `mssql-v2` | SQL Server table `<database>.<namespace>.<table>` |
| `mysql` | MySQL table `<namespace>.<table>` |
| `clickhouse` | ClickHouse table `<namespace>.<table>` |
| `snowflake` | Snowflake table `<database>.<namespace>.<table>` |
| `bigquery` | BigQuery table `<project>.<namespace>.<table>` |
| `databricks` | Unity Catalog table `<catalog>.<namespace>.<table>` |
| `s3`, `gcs`, `azure-blob-storage` | The bucket or container |

Other sources, such as SaaS APIs, start their lineage at the Airbyte source asset, and other destinations end it at the Airbyte destination asset.

The destination namespace follows the connection's namespace rule: the destination's default schema or dataset, the source's own namespace or the custom format with `${SOURCE_NAMESPACE}` filled in. The table is the stream name after the connection's prefix. Names pass through Airbyte's identifier rule, where any character other than a letter, digit or underscore becomes an underscore. Snowflake names are upper case, and PostgreSQL, Redshift, MySQL and Unity Catalog names lower case. A destination connector that names tables another way, such as one with a custom naming setting, gets edges to tables that do not exist.

For databases reached over the network, each edge carries the host and port from the Airbyte connector's settings as a hint, and Marmot picks the zone that owns that address.

## Signing in

Create an application in Airbyte under **Settings > Applications** and give its client ID and secret. The plugin trades them for an access token, which Airbyte Cloud keeps valid for a few minutes, and fetches a new one when it expires. An access token can be given instead, which suits a token minted by another tool. Airbyte offers no sign-in that Marmot can start for you, so the form asks for the credentials.

The application acts with the permissions of the user who created it. Discovery needs read access to the workspaces it catalogues. Tools that change a connection need workspace editor access.

```yaml
api_url: https://airbyte.example.com/api/public/v1
client_id: ${AIRBYTE_CLIENT_ID}
client_secret: ${AIRBYTE_CLIENT_SECRET}
workspaces:
  - 4b8e2a8e-0c1b-4e57-9b8c-2f3d4c5e6f70
```

Leave `api_url` out for Airbyte Cloud. A self-managed Airbyte serves the API at `/api/public/v1` on its own address. Leave `workspaces` empty to catalogue every workspace the application can see.

## Removal

A source, destination, connection or workspace that the API stops listing is withdrawn at the next run. A run fails and withdraws nothing when a list cannot be read or a configured workspace is not visible. It also fails when a connection refers to a source or destination the API did not list.

## Tools

The plugin can start, cancel, pause, resume and clear syncs, and read jobs. Self-hosted, tools run on a runner, a `marmot ingest` process you run with the credentials, and a change happens only if both its pipeline file and its policy file allow it. The pipeline file's `tools` block lists the connections that may change, and an empty `connections` allows no writes:

```yaml
name: airbyte-analytics
runs:
  - airbyte:
      client_id: ${AIRBYTE_CLIENT_ID}
      client_secret: ${AIRBYTE_CLIENT_SECRET}
      tools:
        connections: ["9924bcd0-99be-453d-ba47-c2c9766f7da5"]
        allow_clear: false
```

| Tool | Does | Risk | Undone by |
| --- | --- | --- | --- |
| `get_job` | Returns a job's status, type, timing and the rows and bytes it synced | Read | |
| `list_jobs` | Returns a connection's most recent jobs, at most 100 | Read | |
| `trigger_sync` | Starts a sync of an active connection with no job running | Bounded, self-healing | |
| `cancel_job` | Cancels an unfinished job | Bounded, self-healing | |
| `disable_connection` | Sets an active connection to inactive | Bounded | `enable_connection` |
| `enable_connection` | Sets an inactive connection to active | Bounded | `disable_connection` |
| `clear_connection` | Deletes the connection's data in the destination and resets its sync state | Destructive, irreversible | |

Reads need no entry in `connections`, and every tool reaches only connections in the configured workspaces. Each write is planned first: the plan reads the connection or job and records its state, and the write is refused if that state has changed since. `trigger_sync` and `clear_connection` are refused while a job of the connection is unfinished. `clear_connection` is refused unless `allow_clear` is set. Each request to Airbyte carries the task run that asked for it in its `User-Agent` header.

## Triggers

The `sync_failed` trigger polls the job list and fires once per sync job that has failed or is incomplete, for connections in the configured workspaces. It only reads, and which triggers run, with every parameter, comes from the runner's own policy. Its parameters are `connections`, to watch only some connections, `conditions` (`failed`, `incomplete`), `interval_seconds` (30 to 3600, 60 by default) and `lookback_minutes` (0 to 1440, 60 by default).
