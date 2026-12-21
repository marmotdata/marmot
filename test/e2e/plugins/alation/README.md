# alation fake

Alation is sold only as a paid service, with no free tier or sandbox, so the test points the plugin's `url` setting at a
WireMock fake (`wiremock/wiremock:3.13.3`, Apache-2.0) serving declarative mappings written from Alation's published API
descriptions, not recorded from an instance. Every mapping but sign-in requires the API access token in the `TOKEN`
header, and query parameters are matched as the plugin must send them.

| Mapping | Endpoint | What it returns |
|---|---|---|
| `auth.json` | `POST /integration/v1/createAPIAccessToken/` with the configured refresh token and user ID | 201 with an API access token |
| `datasources.json` | `GET /integration/v1/datasource/`, `GET /integration/v2/datasource/` | the Snowflake data source 7 (host `e2e-acct.snowflakecomputing.com`, with a service account password and owner IDs as traps); no OCF sources |
| `relational.json` | `GET /integration/v2/schema/`, `/table/` (two pages joined by `X-Next-Page`), `/column/` for `ds_id=7` | the schema `ANALYTICS.RAW`, the table `ORDERS` and the view `DAILY_REVENUE`, and their columns; `ORDERS` carries a Steward field with two users, a text and a multi-picker field, an `API Token` field and a field whose value is a URL with a password, an unapplied source tag and a link to the term Order |
| `flags.json` | `GET /integration/flag/` | an endorsement on `ORDERS`, a deprecation with a reason on `DAILY_REVENUE` and a propagated warning the plugin must skip |
| `people.json` | `GET /integration/v2/user/` and `/integration/v1/group/` with `values=id,display_name` | Dana Steward, a user whose display name is an email address, and the group Data Platform, each answered with an email the plugin must ignore |
| `documents.json` | `GET /integration/v2/document/`, `/integration/v2/folder/` | the document Revenue playbook in the folder Finance, with a steward and a link to the term Revenue |
| `glossary.json` | `GET /integration/v1/search/` for otype `glossary_v3`, `GET /integration/v2/term/` | the glossary Sales and the terms Order (related to Revenue, linked to `DAILY_REVENUE`) and Revenue |
| `lineage.json` | `GET /integration/v2/dataflow/` | the dataflow `api/df101` from `ORDERS` to `DAILY_REVENUE`, a column path `AMOUNT` to `TOTAL`, and a path from an external object |
| `zz-catch-all.json` | anything else | 599, so nothing passes through; the test fails on any request it answered |

`fixture/remove` drops the document from the documents list; `fixture/break` changes the description of `ORDERS`. The
test posts them to `/__admin/mappings/import` with a higher priority.

## Sources

Read 2026-12-21, OpenAPI 3.0 files linked from https://documentation.alation.com/llms.txt, no licence or terms stated in
the files:

- `https://documentation.alation.com/openapi/alation-cloud-service-latest/<name>.json` for
  `token-authentication-and-management-apis` (`RefreshTokenPayload`, `APIAccessToken`), `oauth-20-apis-for-service-authorization`
  (`/oauth/v2/token`, `TokenResponse`), `datasources-api` and `data-sources-api-ocf` (`Datasource`), `relational-integration-api`
  (`SchemaResponseObject`, `TableResponseObject`, `ColumnResponseObject`, the custom field value shapes, `limit`, `skip` and
  `X-Next-Page`), `terms-api` (`GetTerm`), `documents-api` (`GetDocument`), `folder-api` (`GetFolder`), `lineage-v2-api`
  (`Dataflow_Payload`, `Dataflow_Paths`), `user-public-api-1` (`User`), `group-public-api` (`Group`), `search-api`
  (`SearchResults`), `custom-fields-api` (the `allowed_otypes` values, such as `groupprofile` and `glossary_term`) and
  `bi-source-api` (`Server`, `Report`, used by the unit tests).
- The Trust Check Flags API reference, `https://documentation.alation.com/api-reference/alation-cloud-service-latest/flags-and-tags/flags-api.md`,
  for `GET /integration/flag/` and its `limit`, `skip` and `include_propagated` parameters.
- Alation's recipe "Check for a Glossary's Existence", which finds term glossaries through the search API with otype `glossary_v3`.
