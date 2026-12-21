# collibra fake

Collibra is a paid product with no free tier or downloadable image, so the suite tests the plugin against a WireMock fake
(`wiremock/wiremock:3.13.3`, Apache-2.0) serving declarative mappings written from Collibra's published API description,
not recorded from a tenant. `fixture/mappings/collibra.json` describes one dataset, so every list, attribute and
relation agrees.

`TestCollibra` points the plugin's `url` at the `collibra` service in `compose.yml`. Every request is matched on the
basic-auth credentials the test configures and on the exact paging parameters the plugin sends (`cursor` and `limit`, or
`offset` and `limit`).

| Mapping | Endpoint | What it returns |
|---|---|---|
| asset types | `GET /rest/2.0/assetTypes` | Database, Schema, Table, a custom Snowflake Table subtype of Table, Column, Business Term and Report |
| communities, domains | `GET /rest/2.0/communities`, `/domains` | Data Office with Finance under it; the Snowflake Catalog and Business Glossary domains in Finance and a Reports domain in Data Office |
| assets | `GET /rest/2.0/assets?domainId=` | per domain; the Snowflake Catalog in two cursor pages: the Edge-style `snowflake_prod>ANALYTICS...` database, schemas, the ORDERS and DAILY_REVENUE tables with their columns, and `legacy_dw>SALES>PUBLIC>INVOICES` from a system with no technology; the Revenue Dashboard report; the Order and Revenue business terms |
| attributes | `GET /rest/2.0/attributes?assetId=` | per asset; ORDERS carries an HTML description, an `API Token` attribute and a connection string with a password in it, which must not reach Marmot |
| tags | `GET /rest/2.0/tags`, `/assets?tagNames=` | certified and pii |
| responsibilities | `GET /rest/2.0/responsibilities` | an owner whose user record holds an email address and phone number, a steward group, a technical steward with no name, a business owner whose first name is an email address, and a steward user that no longer exists |
| users, groups | `GET /rest/2.0/users/{id}`, `/userGroups/{id}` | the users and group above; the missing user answers 404 |
| relation types, relations | `GET /rest/2.0/relationTypes`, `/relations?relationTypeId=` | `is source for` between columns and from DAILY_REVENUE to the report, `represents` from data assets to terms, `relates to` between the terms; a `groups` type whose relations the plugin must not read |
| `zz-catch-all.json` | anything else | 599, so nothing passes through; the test fails on any request it answered |

`fixture/remove` makes the Reports domain list no assets; `fixture/break` changes the ORDERS description. The test posts
them to `/__admin/mappings/import` with a higher priority.

## Sources

Read 2026-12-21:

- Collibra Data Governance Center Core API 2.0, OpenAPI 3.0.3, downloadable without a login from
  https://productresources.collibra.com/docs/downloads/developer/dgc-rest.json (linked from developer.collibra.com; no
  licence is stated in the document, and use of Collibra's developer material is covered by the Collibra Developer Terms):
  `CommunityImpl`, `DomainImpl`, `AssetImpl`, `AttributeImpl`, `RelationImpl`, `RelationTypeImpl`, `ResponsibilityImpl`,
  `AssetTypeImpl`, `Tag`, `User`, `UserGroupImpl`, the paged responses, and the `cursor`, `offset`, `limit`, `domainId`,
  `typePublicIds`, `tagNames`, `assetId`, `relationTypeId`, `resourceIds`, `includeInherited` and `type` parameters.
- The basic authentication and JSON Web Token schemes in the same document and in Collibra's REST API authentication
  tutorial at https://developer.collibra.com/tutorials/collibra-rest-api-authentication.
- The `system>database>schema>table` full names of assets that Edge registers follow Collibra's naming of technical assets.
