# vanta

The fake is the stack's HTTPS proxy (`fakes/proxy`), serving WireMock mappings for `https://api.vanta.com`. The
plugin has no base-URL setting, so it reaches it through `HTTPS_PROXY`.

`POST /oauth/token` matches the JSON client credentials body (`e2e-vanta-client`, `e2e-vanta-secret`, scope
`vanta-api.all:read`, grant type `client_credentials`) and returns the token `vat_e2e_access_token`. Every other
mapping matches `Authorization: Bearer vat_e2e_access_token` and `Accept: application/json`, and each list matches
`pageSize=100` with `pageCursor` absent, or the cursor of its second page.

| Request | Fixture |
|---|---|
| `GET /v1/organization` | the organization whose ID names every asset |
| `GET /v1/frameworks` | SOC 2 and ISO 27001 in the program, GDPR outside it |
| `GET /v1/controls` | three controls on two pages joined by `endCursor`; owners carry email addresses, controls carry custom fields |
| `GET /v1/frameworks/{soc2,iso27001}/controls` | each framework's controls, one control in both |
| `GET /v1/controls/{id}/tests` | the tests mapped to each control, one of them deactivated, none for the custom control |
| `GET /v1/integrations` | AWS, and GitHub with a disabled connection whose error names an org |
| `GET /v1/tests` | a passing test, a failing test with an owner, a test with no failure text and a deactivated test |
| `GET /v1/policies` | an approved policy with German and English copies, and a draft |
| `GET /v1/vendors` | a vendor, an engagement of it and an archived vendor, each with an account manager, notes, contract, sign-in details and custom fields |
| `GET /v1/people`, `/v1/monitored-computers`, `/v1/documents/doc-1/uploads` | privacy traps the plugin must never call |

`fixture/remove` drops the Acceptable Use Policy. `fixture/break` redescribes SOC 2. The test also checks that no
catalogued asset holds any of the trap values and that the proxy journal shows no request to a people, device,
user or evidence path.

Source, read 2026-12-21: Vanta's Manage Vanta OpenAPI 3.0 spec
(https://developer.vanta.com/reference/manage-vanta.json, version 1.0.0) for the paths, parameters, pagination
envelope and the Organization, Framework, Control, Owner, Test, Policy, Vendor and Integration shapes and their
examples; Vanta's authentication guide (https://developer.vanta.com/docs/concepts/authentication.md) for the token
request and response. The mappings are written by hand; the spec file is not copied into the fixture.

The `test_failed` trigger is covered by the plugin's unit tests against a fake of the same shapes. The suite has no
way to run a plugin's triggers through Marmot.
