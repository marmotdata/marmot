# salesforce

The fake is the stack's HTTPS proxy (`fakes/proxy`), serving WireMock mappings for `https://login.salesforce.com`
and an org's My Domain instance, `https://e2e-shop.my.salesforce.com`. Both are HTTPS on Salesforce's domain, and
the plugin only sends credentials to Salesforce hosts, so it reaches the fake through `HTTPS_PROXY`.

The test signs in with the JWT bearer flow and an RSA key it makes for the run. The token mapping matches the
form's `grant_type` and the shape of the `assertion` (three base64url parts); the fake cannot check the signature,
which the plugin's unit tests do. Every other mapping matches `Authorization: Bearer` with the token the fake
issued and `Accept: application/json`, and each query matches its exact SOQL in `q`.

| Request | Fixture |
|---|---|
| `POST login.salesforce.com/services/oauth2/token` | an access token and `instance_url` naming the instance |
| `GET /services/data/v62.0/sobjects/` | Account, Case, Contact, Invoice__c, Knowledge__kav, Lead (not queryable), Region_Settings__c (a custom setting) and User |
| `GET /services/data/v62.0/sobjects/<name>/describe/` | Account (picklist with an inactive value, active and inactive record types), Case, Contact, Invoice__c (help text, formula, external ID), Knowledge__kav (a rich text body field) |
| `GET /services/data/v62.0/query/` | Knowledge articles with the data category subquery, reports and dashboards |
| `GET /services/data/v62.0/analytics/reports/<id>/describe` | a standard (`AccountList`) and a custom object (`CustomEntity$Invoice__c`) report type |
| `GET /services/data/v62.0/analytics/dashboards/<id>/describe` | components naming a catalogued report by its 15-character ID, an uncatalogued report and no report |

`fixture/remove` drops Invoice__c from `describeGlobal`. `fixture/break` relabels Account.

Sources (read 2026-12-20): the REST API Developer Guide,
https://developer.salesforce.com/docs/atlas.en-us.api_rest.meta/api_rest/ (Describe Global, sObject Describe,
Query and its `nextRecordsUrl`, and the error response array of `message` and `errorCode`); OAuth 2.0 JWT Bearer
Flow for Server-to-Server Integration,
https://help.salesforce.com/s/articleView?id=sf.remoteaccess_oauth_jwt_flow.htm (the token request and response);
the Reports and Dashboards REST API Developer Guide,
https://developer.salesforce.com/docs/atlas.en-us.api_analytics.meta/api_analytics/ (report describe
`reportMetadata.reportType`, dashboard describe `components[].reportId`); and the response examples of the
Salesforce Platform APIs Postman collection, https://github.com/forcedotcom/postman-salesforce-apis. Check these
when updating the fake.
