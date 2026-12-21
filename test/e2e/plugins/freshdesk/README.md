# freshdesk

The fake is the stack's HTTPS proxy (`fakes/proxy`), serving WireMock mappings for `https://e2e-acme.freshdesk.com`.
The plugin builds the address from the domain on freshdesk.com, so it reaches it through `HTTPS_PROXY`.

Each mapping matches `Authorization: Basic` for the API key `e2e-freshdesk-key` with the password `X`,
`Accept: application/json`, and, on a paged list, `per_page=100` and `page=1`. The ticket field list is matched with
neither, as Freshdesk does not page it. No ticket or contact endpoint is served, so a request for one fails the test.

| Request | Fixture |
|---|---|
| `GET /api/v2/solutions/categories`, `.../categories/{id}/folders`, `.../folders/7021/subfolders` | Getting started with Accounts (all users) and its nested Passwords folder (logged-in users); Internal with Runbooks (agents only, with a customer company ID) |
| `GET /api/v2/solutions/folders/{id}/articles` | Accounts' articles in two pages joined by a `Link` header, a published article and a draft; Passwords' article with HTML, a script element and a repeated tag; Runbooks' article. Each carries hits, votes and SEO data |
| `GET /api/v2/agents` | three agents with email, phone, mobile, job title and signature the plugin must not keep |
| `GET /api/v2/groups`, `/api/v2/groups/{id}` | Tier 1 (escalation after 30m to an agent, round robin, two agents) and Billing |
| `GET /api/v2/ticket_fields` | requester and agent fields whose choices are people, status, priority, a dropdown and a nested field |
| `GET /api/v2/products`, `/api/v2/email/mailboxes` | one product with a support address; a custom mailbox with server credentials linking it to Tier 1, and a general mailbox |
| `GET /api/v2/sla_policies` | an active policy with four targets for Tier 1, a customer company and escalation agents; an inactive policy |
| `GET /api/v2/automations/{1,3,4}/rules` | a ticket creation rule whose condition holds a customer address and whose webhook action holds credentials; a ticket update rule with two events and an email body; an inactive rule; no hourly rules |

`fixture/remove` drops the Escalate urgent updates rule. `fixture/break` redescribes the Getting started category.
The test also checks that no catalogued asset holds any of the addresses, credentials or texts above.

Source, read 2026-12-21: Freshdesk's API reference (https://developers.freshdesk.com/api/) for authentication,
pagination (`page`, `per_page` and the `Link` header), rate limit headers, the error body, and the solution category,
folder and article, agent, group, ticket field, product, email mailbox, SLA policy and automation rule shapes and
paths.

The tools and the `ticket_created` trigger are covered by the plugin's unit tests against a fake of the same shapes
and over the wire through `plugintest.Build`. The suite has no way to call a plugin's tools through Marmot.
