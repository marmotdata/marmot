# ga4

The fake is the stack's HTTPS proxy (`fakes/proxy`), serving WireMock mappings for `oauth2.googleapis.com` and
`analyticsadmin.googleapis.com`. The plugin uses the Google API client's default endpoint and has no endpoint setting,
so it reaches the fake through `HTTPS_PROXY`. The test generates a throwaway service account key whose `token_uri` is
Google's, which the proxy answers.

| Host and endpoint | Fixture |
|---|---|
| `POST oauth2.googleapis.com/token` (JWT bearer grant) | an access token for the generated key |
| `GET /v1beta/accounts` | Kelp Ltd (account 100) |
| `GET /v1beta/properties?filter=ancestor:accounts/100` | Kelp web (property 2001) |
| `GET /v1beta/properties/2001/customDimensions`, two pages by `pageToken` | plan_tier (user scope), article_id (event scope) |
| `GET .../customMetrics` | basket_value (currency, revenue data) |
| `GET .../dataStreams` | a web stream with measurement ID G-KELP12345 |
| `GET .../keyEvents` | purchase (default) and sign_up (custom, with a default value) |
| `GET .../firebaseLinks`, `.../googleAdsLinks` | one Firebase project and two Google Ads accounts, each with a creator email |
| `GET /v1alpha/properties/2001/audiences` | Purchasers (a filter value holding an email) and Engaged readers |
| `GET /v1alpha/properties/2001/bigQueryLinks` | an export to project number 987654321012 in the EU |

Every Admin API mapping matches `Authorization: Bearer ya29.e2e-access-token`, `pageSize=200` and the exact `fields`
mask the plugin sends. Privacy traps: Google Ads link creator emails, an audience filter value, and mappings for
account and property access bindings, Measurement Protocol secrets (with a secret value), access reports and the
Data API, which the test fails on if the plugin calls any of them. `fixture/remove` drops Engaged readers from the
audience list. `fixture/break` renames Kelp web.

Sources: Google's Analytics Admin API discovery documents (Apache-2.0, published by Google and vendored in
`google.golang.org/api` v0.319.0, revision 20261102), v1beta at
https://analyticsadmin.googleapis.com/$discovery/rest?version=v1beta and v1alpha (audiences and BigQuery links) at
https://analyticsadmin.googleapis.com/$discovery/rest?version=v1alpha, with the references
https://developers.google.com/analytics/devguides/config/admin/v1/rest and the service account flow at
https://developers.google.com/identity/protocols/oauth2/service-account. Check these when updating the fake.
