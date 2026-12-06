The NiFi plugin catalogues Apache NiFi flows through the REST API. Each process group becomes a Pipeline, each processor a Task, and the connections between them become lineage. Well-known processors are also linked to the S3 and GCS buckets, Azure Blob containers, Kafka topics, database tables and Elasticsearch indexes they read or write.

NiFi records provenance events, not runs, so the plugin records no run history.

## Required permissions

The user needs `view the user interface` and read access to the process groups to discover, plus read access to controller services for table lineage through connection pools. With a username and password, the plugin exchanges them for a bearer token.

## Naming

A Pipeline is named after its process group and a Task after its processor, and their MRNs carry the whole path from the root group, for example `mrn://asset/task/nifi/nifi-flow.ingest.generate-orders`. Set `zone` when you catalogue more than one NiFi, for example `mrn://asset/pipeline/nifi@prod/nifi-flow`.

Tables, topics and buckets are named the way their own plugins name them, for example `<database>.<schema>.<table>` for PostgreSQL. The JDBC URL of a connection pool and the bootstrap servers of a Kafka processor give the edge a host hint so Marmot can pick the right zone.
