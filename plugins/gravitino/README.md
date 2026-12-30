The Apache Gravitino plugin imports the metalakes, catalogs, schemas, tables, views, filesets, topics and models of a Gravitino server, with the tags, owners, policies and domains Gravitino holds on them. From Gravitino 2.0 it also imports each metalake's glossary: terms keep their broader and related terms and are linked to the objects they are bound to. It draws `CONTAINS` lineage from each metalake to its catalogs, from each catalog to its schemas and from each schema to what it holds, and a `REFERENCES` edge from a fileset to the S3 or GCS bucket or Azure container its files live in.

## Supported versions

Gravitino 1.0 and later. Gravitino 0.x has no policies, so turn off `include_policies` to read it. Glossary terms and domains need Gravitino 2.0; on an older server the plugin reads everything else. Views are read from catalogs that support them; JDBC catalogs do not.

## Before you start

With simple authentication the plugin sends the user name you give, or reads as the anonymous user. With OAuth, register a client for the plugin on the OAuth server Gravitino trusts and grant it the client credentials flow; the scope is usually the audience Gravitino expects. Kerberos is not supported.

The user needs to read the metalakes, catalogs and their contents. With authorization on, Gravitino shows the user only the glossary terms it has `VIEW_DEFINITION` on and the domains it has `USE_DOMAIN` on, so grant both on the metalake to import the whole glossary and every domain. Gravitino serves owners only when `gravitino.authorization.enable` is `true`; with it off, the plugin imports everything else and no owners.

With authorization on, Gravitino also leaves out catalogs, schemas, tables, views, filesets, topics and models that the user may not see, without an error. So when a run finds a catalog or schema with nothing in it that held something before, Marmot keeps what it held and the run succeeds with a warning. If the objects are still in Gravitino, grant the user access to them again. If they were deleted, delete their assets in Marmot.

## Naming

Gravitino federates other systems, so an object in a catalog that reads one Marmot has a plugin for is named the way that plugin names it, and the two merge into one asset. A table in a `jdbc-postgresql` catalog becomes `mrn://asset/table/postgresql/<database>.<schema>.<table>`, with the database taken from `jdbc-database` or the `jdbc-url`. Tables in `jdbc-mysql`, `jdbc-doris`, `jdbc-starrocks`, `hive`, `lakehouse-iceberg` and `glue` catalogs become `<schema>.<table>` under MySQL, Doris, StarRocks, Hive, Iceberg and Glue, and their schemas become that plugin's database or namespace. A Kafka topic becomes `mrn://asset/topic/kafka/<topic>`. When both plugins describe an asset, the native plugin's description, columns and metadata are shown and Gravitino adds its tags, owners, policies, domains and glossary terms.

Map each catalog to the zone of the system it reads in `catalog_zones`, so its objects land on the assets that system's own pipeline made. A catalog left out passes on the host from its connection properties, which Marmot matches to a zone when a native pipeline connected to the same address.

Metalakes, catalogs, filesets, models, and the objects of catalogs with no native twin, such as Paimon or Hudi, stay under Gravitino, named from the metalake down, for example `mrn://asset/fileset/gravitino/<metalake>.<catalog>.<schema>.<fileset>`.

Owners are recorded by their Gravitino user or group name only. Properties whose name suggests a password, secret, token, key or credential are left out. Tags, policies and domains inherited from a catalog, schema or parent domain stay on the asset or domain they were assigned to, and column tags and terms are not read. Draft domains and draft terms are left out. A term with several broader terms sits under the first by name and is related to the others. Glossary term names are shared across Marmot, so a term of the same name in two metalakes becomes one term with the first metalake's definition.
