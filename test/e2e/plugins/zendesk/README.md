# zendesk

The fake is the stack's HTTPS proxy (`fakes/proxy`), serving WireMock mappings for `https://e2e-acme.zendesk.com`, the
account, and `https://e2e-acme-docs.zendesk.com`, a second brand whose help center Zendesk serves on its own subdomain.
The plugin builds both addresses from subdomains on zendesk.com, so it reaches them through `HTTPS_PROXY`.

Each mapping matches `Authorization: Basic` for `e2e-agent@acme.example/token` with the token `e2e-zendesk-token`,
`Accept: application/json`, and cursor pagination's `page[size]=100` with `page[after]` absent on a first page.

| Request | Fixture |
|---|---|
| `GET /api/v2/brands` | Acme (the account's subdomain, help center enabled, offers the default form), Acme Docs (help center restricted), a deleted brand and a brand without a help center |
| `GET /api/v2/help_center/categories`, `sections`, `articles` on each host | Getting started with Accounts and its nested Passwords section; API with Authentication. Acme's articles come in two pages joined by `meta.after_cursor`: a published article with HTML, labels and a script element, a draft, and one restricted to a user segment |
| `GET /api/v2/users/show_many?ids=9001,9002` | the two authors, with email and phone fields the plugin must not keep |
| `GET /api/v2/groups` | Tier 1, Billing and a deleted group |
| `GET /api/v2/ticket_fields`, `/api/v2/ticket_forms` | four fields, one inactive; the default form and an inactive form |
| `GET /api/v2/macros`, `triggers`, `automations`, `views` | a shared macro, a personal macro, a macro restricted to Billing and an inactive macro, each with actions; one trigger, automation and group-restricted view |
| `GET /api/v2/slas/policies` | one policy with two targets |

`fixture/remove` drops the Billing reply macro. `fixture/break` redescribes the Getting started category.

Sources, read 2026-12-20: Zendesk's published OpenAPI descriptions for the Support API
(https://developer.zendesk.com/zendesk/oas.yaml) and the Help Center API (https://developer.zendesk.com/help_center/oas.yaml)
for the paths and the brand, group, ticket field, ticket form, macro, trigger, automation, view, SLA policy, user,
category, section and article shapes, and Zendesk's guide to cursor pagination
(https://developer.zendesk.com/api-reference/introduction/pagination/) for `page[size]`, `page[after]` and `meta`.

The tools and the `urgent_ticket` trigger are covered by the plugin's unit tests against a fake of the same shapes and
over the wire through `plugintest.Build`. The suite has no way to call a plugin's tools through Marmot.
