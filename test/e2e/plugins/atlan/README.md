# atlan fake

Atlan is a paid SaaS catalog with no local edition, so `TestAtlan` points the plugin's `base_url` at a WireMock fake
(`wiremock/wiremock:3.13.3`, Apache-2.0) serving declarative mappings in `fixture/mappings`. They were written from
Atlan's published API description, not recorded from a tenant. Every request is matched on the bearer token the test configures.

| Mapping | Endpoint | What it returns |
|---|---|---|
| `typedefs.json` | `GET /api/meta/types/typedefs/?type=CLASSIFICATION` and `?type=BUSINESS_METADATA` | the PII and Finance Atlan tags, and the Governance custom metadata set with a secret attribute and an archived one, by internal ID |
| `search.json` | `POST /api/meta/search/indexsearch`, matched on the plugin's `dsl.query`, `from`, `size` and sort | the Snowflake and dbt connections; the database `ANALYTICS`, schema `RAW`, table `ORDERS` and dbt model `stg_orders` (only when the Governance attributes are asked for); the columns of `ORDERS`; and, by `__guid`, the process from `stg_orders` to `ORDERS` and its column process |
| `glossary.json` | the same endpoint for `AtlasGlossary`, `AtlasGlossaryCategory` and `AtlasGlossaryTerm` | the Atlan Commerce glossary, its Sales category and the terms Order (in Sales, seeAlso Revenue) and Revenue, both assigned to `ORDERS` |
| `zz-catch-all.json` | anything else | 599, so nothing passes through; the test fails on any request it answered |

`ORDERS` carries a certificate, its own PII tag and a Finance tag propagated from another asset, owners that include
email addresses, an announcement naming an email address, and custom metadata holding a token and a URL with a
password. The Snowflake connection also lists an email owner.

`fixture/remove` drops the dbt connection from the connection search; `fixture/break` drops the PII tag from `ORDERS`.
The test posts them to `/__admin/mappings/import` with a higher priority.

## Sources

Read 2026-12-21:

- Atlan's raw REST examples in its developer documentation (docs.atlan.com, formerly developer.atlan.com): the index
  search request (`dsl` with `from`, `size`, `query`, `track_total_hits`; `attributes`, `relationAttributes`,
  `suppressLogs`, `showSearchScore`, `excludeMeanings`, `excludeClassifications`) and the lineage list request.
- github.com/atlanhq/atlan-python (Apache-2.0): the endpoint constants in `pyatlan/client/constants.py` (`api/meta/`
  prefix, `search/indexsearch`, `types/typedefs/`); `IndexSearchResults` parsing of `approximateCount` and `entities`
  in `pyatlan/client/common/asset.py`; the asset models in `pyatlan/model/assets` (search fields `__state`,
  `__typeName.keyword`, `__guid`, `connectionQualifiedName`; attributes `connectorName`, `certificateStatus`,
  `certificateStatusMessage`, `ownerUsers`, `ownerGroups`, `userDescription`, `meanings`, `inputToProcesses`,
  `outputFromProcesses`; Connection `category`, `host`, `port`; Column `dataType`, `order`, `isNullable`, `isPrimary`;
  Process `inputs`, `outputs`, `columnProcesses`; ColumnProcess `process`; glossary `anchor`, `parentCategory`,
  `categories`, `seeAlso`, `synonyms`, `assignedEntities`); the `Referenceable` entity header (`classifications`,
  `businessAttributes`, `meanings` with `termGuid`); `pyatlan/model/typedef.py` (`classificationDefs`,
  `businessMetadataDefs`, `attributeDefs`, `options.isArchived`); the custom metadata cache's `set.attribute` search
  attribute names; and the entity fixture `tests/unit/data/asset_responses/get_by_guid.json` for the shape of
  references (`guid`, `typeName`, `uniqueAttributes`). Qualified name forms (`default/<connector>/<epoch>/...`,
  `<connection>/topic/<name>`, `<connection>/<bucket ARN>`) follow the SDK's `creator` methods.
