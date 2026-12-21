The Atlas plugin imports the entities, classifications, business metadata, glossaries and lineage of an Apache Atlas server, or of the Data Map of a Microsoft Purview account, which serves the same Atlas v2 API. Glossaries become glossary terms, with categories as parent terms, seeAlso and synonym terms as related terms, and links to the assets each term is assigned to. Lineage comes from Atlas processes: each process becomes an asset with `FEEDS` edges from what it reads and `PRODUCES` edges to what it writes, and column lineage from Hive column lineage or Purview column mappings rides on a `DEPENDS_ON` edge between the datasets.

## Supported versions

Apache Atlas 2.x and the Purview Data Map API version 2023-09-01. Atlas signs in with basic authentication, file or LDAP users alike; Kerberos (SPNEGO) is not supported.

## Before you start

For Atlas, the user needs read access to entities, types and glossaries in Atlas's authorizer, or in Ranger when Atlas uses it.

For Purview, register an app in Microsoft Entra ID, create a client secret for it and, in the Purview governance portal, add the app as a Data Reader on the collections to import; the root collection covers all of them and the glossary. The plugin signs in with the client credentials flow for the `https://purview.azure.net/.default` scope.

## Naming

Atlas describes systems that Marmot often catalogues itself, so an entity of such a system is named the way that system's plugin names it, and both merge into one asset. A `hive_table` with the qualified name `shop.orders@primary` becomes `mrn://asset/table/hive/shop.orders`, a `hive_db` the Hive database, a `kafka_topic` the Kafka topic and an S3 bucket the S3 bucket. In Purview, an Azure SQL or SQL Server table `mssql://<server>/<database>/<schema>/<table>` becomes `mrn://asset/table/sql-server/<database>.<schema>.<table>`, and a Blob Storage or Data Lake container the Azure Blob Storage container. An `rdbms_table` is named from its database and the `rdbms_type` of its instance, for engines whose tables Marmot names without a schema, or when the table name is `schema.table`.

Map each Atlas cluster, or each Purview server or storage account host, to the zone of its own pipeline in `system_zones`, so its entities land on that pipeline's assets. Without an entry a Purview SQL entity carries its server's address, which Marmot matches to the zone of a SQL Server pipeline that connected to it, and a Hive entity takes no zone. Processes and entities of other types, such as HBase tables or Data Lake files, stay under Atlas or Purview, named by their type and qualified name.

Turn on `attach_only` when every system Atlas describes already has its own pipeline and Atlas should only add its classifications, owners and glossary links to those assets.

## Limits

Owners are recorded by user name only: an owner that is an email address or an object ID is left out, and Purview contacts, which hold only Entra object IDs, are not read. Business metadata, custom attributes and Hive parameters whose name or value suggests a credential are left out, as are Hive statistics. A classification Atlas propagated along lineage stays on the entity it was assigned to.
