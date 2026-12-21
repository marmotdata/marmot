The Apache Gravitino plugin imports the metalakes, catalogs, schemas, tables, views, filesets, topics and models of a Gravitino server, with the tags, owners and policies Gravitino holds on them. It draws `CONTAINS` lineage from each metalake to its catalogs, from each catalog to its schemas and from each schema to what it holds, and a `REFERENCES` edge from a fileset to the S3 or GCS bucket or Azure container its files live in.

## Supported versions

Gravitino 1.0 and later. Gravitino 0.x has no policies, so turn off `include_policies` to read it. Views are read from catalogs that support them; JDBC catalogs do not.

## Before you start

With simple authentication the plugin sends the user name you give, or reads as the anonymous user. With OAuth, register a client for the plugin on the OAuth server Gravitino trusts and grant it the client credentials flow; the scope is usually the audience Gravitino expects. Kerberos is not supported.

The user needs to read the metalakes, catalogs and their contents. Gravitino serves owners only when `gravitino.authorization.enable` is `true`; with it off, the plugin imports everything else and no owners.

## Naming

Gravitino federates other systems, so an object in a catalog that reads one Marmot has a plugin for is named the way that plugin names it, and the two merge into one asset. A table in a `jdbc-postgresql` catalog becomes `mrn://asset/table/postgresql/<database>.<schema>.<table>`, with the database taken from `jdbc-database` or the `jdbc-url`. Tables in `jdbc-mysql`, `jdbc-doris`, `jdbc-starrocks`, `hive`, `lakehouse-iceberg` and `glue` catalogs become `<schema>.<table>` under MySQL, Doris, StarRocks, Hive, Iceberg and Glue, and their schemas become that plugin's database or namespace. A Kafka topic becomes `mrn://asset/topic/kafka/<topic>`. When both plugins describe an asset, the native plugin's description, columns and metadata are shown and Gravitino adds its tags, owners and policies.

Map each catalog to the zone of the system it reads in `catalog_zones`, so its objects land on the assets that system's own pipeline made. A catalog left out passes on the host from its connection properties, which Marmot matches to a zone when a native pipeline connected to the same address.

Metalakes, catalogs, filesets, models, and the objects of catalogs with no native twin, such as Paimon or Hudi, stay under Gravitino, named from the metalake down, for example `mrn://asset/fileset/gravitino/<metalake>.<catalog>.<schema>.<fileset>`.

Owners are recorded by their Gravitino user or group name only. Properties whose name suggests a password, secret, token, key or credential are left out. Tags and policies inherited from a catalog or schema stay on the asset they were assigned to, and column tags are not read.
