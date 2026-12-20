# okta

The fake is the stack's HTTPS proxy (`fakes/proxy`), serving WireMock mappings for `https://e2e-acme.okta.com`.
Okta's official Go SDK, which the plugin uses, sends every request to the org URL's host over https on the default
port, so the plugin reaches the fake through `HTTPS_PROXY` rather than a local address.

Each mapping matches the `Authorization: SSWS e2e-okta-token` header (an API token), `Accept: application/json`,
`limit=200` on every list and the absence or value of the `after` cursor. Every list answers with Okta's `Link`
header (`rel="self"`, and `rel="next"` with an `after` cursor when there is another page).

| Request | Fixture |
|---|---|
| `GET /api/v1/groups` | two pages: Engineering and Data Platform (`OKTA_GROUP`), then after `00gE2EADFIN000000001` AD Finance (`APP_GROUP` imported from acme.local, with directory attributes) and Everyone (`BUILT_IN`) |
| `GET /api/v1/apps` | Snowflake (SAML 2.0), Old wiki (inactive bookmark), acme.local (a directory integration with no `signOnMode`), Expense tool (OpenID Connect, with a client secret the plugin must not read) |
| `GET /api/v1/groups/rules` | Data engineers (active, `isMemberOfGroup` Engineering, assigns Data Platform) and Old contractors (inactive) |
| `GET /api/v1/apps/{id}/groups` | Snowflake: Engineering, Data Platform and AD Finance, each with an app profile; acme.local and Expense tool: none |
| `GET /api/v1/groups/{id}/users` | Engineering: Ada (active) and Old (deprovisioned); Data Platform: Grace, with a display name; AD Finance: none. Users carry phone numbers, a second email, title, employee number and manager, which the plugin must not read |

`fixture/remove` drops Expense tool from the application list. `fixture/break` redescribes Engineering and drops Data
Platform from the first page of groups.

Source: Okta's published OpenAPI description of the Management API,
https://github.com/okta/okta-management-openapi-spec (`dist/current/management-minimal.yaml`, schemas `Group`,
`User`, `Application`, `ApplicationGroupAssignment` and `GroupRule`), and its pagination guide at
https://developer.okta.com/docs/api/#pagination (`Link` headers with an `after` cursor). Check these when updating the fake.
