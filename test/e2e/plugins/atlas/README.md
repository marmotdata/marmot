# atlas fakes

The atlas plugin has two flavours, and the suite tests each against a WireMock fake (`wiremock/wiremock:3.13.3`, Apache-2.0)
serving declarative mappings written from the vendors' published API descriptions, not recorded from a server.

There is no official Apache Atlas image. The community `sburn/apache-atlas:2.3.0` image, which bundles HBase and Solr,
measured 1.49 GB compressed, 2.08 GB unpacked and 2.25 GiB resident once it served `/api/atlas/admin/version` (after
about 50 seconds, measured 2026-12-21), so the suite uses fakes instead.

## Atlas

`TestAtlas` points the plugin's `url` at the `atlas` service in `compose.yml`, which serves `fixture/atlas/mappings`. Every
request is matched on the basic-auth credentials the test configures.

| Mapping | Endpoint | What it returns |
|---|---|---|
| `search.json` | `POST /api/atlas/v2/search/basic` for `Asset` with subtypes | the Hive database `shop`, the tables `orders` and `daily_revenue`, the Hive process between them and its column lineage, the Kafka topic `orders.events`, and a column the plugin must skip |
| `entities.json` | `GET /api/atlas/v2/entity/bulk` with exactly those GUIDs | the entities, with columns, partition keys and the storage descriptor as `referredEntities`; `orders` carries its own PII classification and one propagated from another entity, a label, an owner email address, business metadata and a custom attribute holding credentials, and a statistics- and secret-laden `parameters` map |
| `glossary.json` | `GET /api/atlas/v2/glossary`, `.../{guid}/categories`, `.../{guid}/terms` | the Sales glossary, its Commerce category and the terms Order (in Commerce, seeAlso Revenue, assigned to `daily_revenue`) and Revenue |
| `zz-catch-all.json` | anything else | 599, so nothing passes through; the test fails on any request it answered |

`fixture/atlas/remove` drops the topic from the search and the bulk read; `fixture/atlas/break` drops the PII
classification from `orders`. The test posts them to `/__admin/mappings/import` with a higher priority.

## Purview

`TestPurview` reaches `login.microsoftonline.com` and `e2epurview.purview.azure.com` through the stack's HTTPS proxy
(`fakes/proxy`) and its test CA, serving `fixture/purview/mappings`. Microsoft's identity library calls those fixed hosts,
so they cannot be pointed elsewhere.

| Mapping | Endpoint | What it returns |
|---|---|---|
| `login.json` | instance discovery, the tenant's OpenID configuration and `POST /<tenant>/oauth2/v2.0/token` | a token for the client credentials grant, matched on the client ID, secret and the `https://purview.azure.net/.default` scope |
| `search.json` | `POST /datamap/api/search/query?api-version=2023-09-01` filtered on collection `e2e-finance` | an Azure SQL database and table, one of its columns and a Data Lake file |
| `entities.json` | `GET /datamap/api/atlas/v2/entity/bulk` | those entities and, in a second read, the Data Factory copy activity the table's `inputToProcesses` names, with a `columnMapping`; the table carries owner and expert contacts that hold only Entra object IDs and notes, an owner attribute that is an object ID, and business metadata with a secret |
| `glossary.json` | `GET /datamap/api/atlas/v2/glossary`, `.../categories`, `.../terms` | the E2E Purview glossary and its Order term, assigned to the table |

`fixture/purview/remove` drops the database; `fixture/purview/break` changes the table's description.

## Sources

Read 2026-12-21:

- Apache Atlas REST API v2, Swagger 2.0 at https://atlas.apache.org/api/v2/ui/swagger.json (release 2.5.0): `SearchParameters`,
  `AtlasSearchResult`, `AtlasEntitiesWithExtInfo`, `AtlasRelatedObjectId`, `AtlasGlossary`, `AtlasGlossaryCategory`,
  `AtlasGlossaryTerm`, `AtlasRelatedTermHeader`. Hive, Kafka and process type attributes (`qualifiedName` forms
  `db.table@cluster`, `db.table.column@cluster`, `topic@cluster`; `inputs`, `outputs`, `columnLineages`, `query`,
  `depenendencyType`, `expression`) follow the type definitions in Atlas's `addons/models` at release 2.5.0.
- Microsoft Purview Data Map, `specification/purview/data-plane/datamap/stable/2023-09-01/purviewdatamap.json` in
  https://github.com/Azure/azure-rest-api-specs (MIT): the `{endpoint}/datamap/api` host template, `QueryOptions` and
  `QueryResult` for search, `AtlasEntity` (`collectionId`, `contacts`, `meanings`), `ContactInfo` and the glossary shapes.
  The `mssql://<server>/<database>/<schema>/<table>` qualified names and the copy activity's `columnMapping` follow
  Purview's documentation of Azure SQL Database scanning and of Data Factory lineage.
- The Microsoft identity platform client credentials flow and OpenID Connect discovery document
  (https://learn.microsoft.com/en-us/entra/identity-platform/v2-oauth2-client-creds-grant-flow).
