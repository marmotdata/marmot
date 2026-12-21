# onetrust fake

OneTrust is paid only and publishes no emulator, so the test points the plugin's `api_base` at one WireMock (`wiremock/wiremock:3.13.3`, Apache-2.0) serving declarative mappings.

Source of truth: OneTrust's published OpenAPI 3.1 documents, each stating Apache 2.0 in `info.license`, read 2026-12-21 from `https://developer.onetrust.com/onetrust/openapi/`: `platform-access-management.json` (`GetOAuthToken`), `privacy-automation-data-mapping-automation.json` (`getListOfInventoriesUsingGET`, the inventory details response, `getSchemaUsingGET`, the relations list, `listPersonalData`), `data-use-governance-data-catalog.json` (`Get Catalog Search Results V2` with `x-onetrust-continuationToken`, `Get Data Asset`), `privacy-automation-data-subject-request-dsr-automation.json` (`Get List of Requests`) and `consent-preferences-universal-consent-preference-management-oas.json` (`Get List of Data Subjects`). Bodies use only fields those documents define, with the documented example values where they give one. The inventory schema's attributes are tenant-defined, so purpose, legal basis and retention sit in custom fields (`customField1001` to `1003`) named in the schema answer, as OneTrust's schema example shows custom attributes. The catalog search response leaves `documentType` free-form; the fixture uses the data asset `type` values (`COLUMN`, `DATABASE`, `TABLE`).

Every call but the token carries `Authorization: Bearer e2e-onetrust-token`; the token mapping matches the multipart `client_credentials` grant for `e2e-onetrust-client` / `e2e-onetrust-secret`. Lists match `page=0&size=50`; processing activities come over two pages, the catalog search over two pages joined by the continuation token header. The catch-all answers 599, and the test fails on any request it answered.

| Mapping | What it returns |
|---|---|
| `token.json` | an access token |
| `list-*.json`, `detail-*.json` | processing activities Customer onboarding and Marketing analytics, assets Customer database and CRM, the vendor Mailer Inc and the legal entity Acme Ltd; owners include an email address and an owner known only by ID, records carry creators' email addresses, the vendor a contact email and a phone number |
| `schema-processing-activities.json` | the processing activity attributes, naming Purpose, Legal Basis and Retention Period |
| `relations-*.json` | onboarding uses both assets, the vendor and the entity; marketing uses CRM and an asset that is not listed; CRM shares data with the vendor |
| `personal-data-*.json` | Email Address and Date of Birth on onboarding, a hidden Bank Account Number, Email Address on Customer database |
| `search-page*.json`, `data-asset-*.json` | the PostgreSQL columns `email` (approved, PII), `date_of_birth` (pending), `country` (approved and rejected tags) and `notes` of `shop.public.customers`, the database linked to Customer database, and data stewards with email addresses |
| `trap-dsar-requestqueues.json`, `trap-consent-profiles.json` | a data subject request and a consent profile with email addresses; the test fails if either is called |
| `zz-catch-all.json` | 599 for anything else |

`fixture/remove/` stops listing Acme Ltd and `fixture/break/` changes the vendor's service type; the test posts them to `/__admin/mappings` with a higher priority. `TestOneTrustAttachOnly` resets the mappings first and creates the `customers` table asset itself, standing in for the PostgreSQL plugin.
