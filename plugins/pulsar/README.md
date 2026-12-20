The Pulsar plugin catalogues an Apache Pulsar or StreamNative Cloud cluster through its admin REST API: tenants, namespaces with their retention, TTL, backlog quota and schema policies, topics with their schemas and subscriptions, and Pulsar Functions and IO sources and sinks. Lineage runs from each namespace to its topics, from input topics through functions to their output topics, and through IO connectors to the tables, indexes, topics, collections and buckets they read or write.

## Supported versions

The plugin uses the admin API v2 for tenants, namespaces and topics and v3 for functions and connectors, which Pulsar 2.x, 3.x, 4.x and 5.x serve. A cluster without a functions worker is catalogued without functions and connectors.

## Before you start

Point `admin_url` at a broker or proxy's HTTP service. On a cluster with authentication, sign in with a JWT, or with OAuth2 client credentials, which StreamNative Cloud uses: take the issuer URL, client ID and client secret from a service account's key file, and the audience from the cluster's details page.

The role needs to list and read tenants, namespaces, topics, schemas and subscriptions, and to read function, source and sink configs. A superuser role covers all of it. Otherwise, make the role an admin of each tenant to catalogue, which also covers the tools in that tenant.

## Naming

A tenant is named by its name, a namespace as `<tenant>.<namespace>` and a topic as `<tenant>.<namespace>.<topic>`, for example `mrn://asset/topic/pulsar@prod/shop.orders.created`. A partitioned topic is one asset, and its partitions are not catalogued on their own. Functions, sources and sinks are named `<tenant>.<namespace>.<name>`; sources and sinks are catalogued as pipelines. Set `zone` when you catalogue more than one cluster.

IO connectors are matched by their built-in archive or class: the JDBC sinks for PostgreSQL, MariaDB and ClickHouse, Elasticsearch, Kafka, MongoDB, Cassandra, Kinesis, the cloud storage sink and the Debezium sources for PostgreSQL, MySQL, SQL Server and MongoDB. The host each connector names is passed on, so Marmot can pick the zone that owns it. Other connectors are catalogued with lineage to and from their topics only.

## Limits

A non-persistent topic that is not partitioned exists only while clients use it, so it is not catalogued. Connector and user config values are recorded only when their key does not suggest a credential, and URLs keep only their host and path. Pulsar keeps real secrets in a separate secrets map, which the plugin never reads.
