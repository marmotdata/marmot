# intercom

The fake is the stack's HTTPS proxy (`fakes/proxy`), serving WireMock mappings for `https://api.intercom.io`.
The plugin has no endpoint setting, only a region, so it reaches the fake through `HTTPS_PROXY`.

Each mapping matches the `Authorization: Bearer e2e-intercom-token`, `Intercom-Version: 2.14` (2.16 on
`/articles`) and `Accept: application/json` headers, and `page` and `per_page` (50) on the paged lists.

| Request | Fixture |
|---|---|
| `GET /me` | Ada Lovelace in workspace `e2eacme`, whose ID names every asset |
| `GET /admins` | Ada Lovelace and Grace Hopper, with email addresses, job titles and an avatar the plugin must not read |
| `GET /help_center/help_centers` | Acme Help Center (11) |
| `GET /help_center/collections` | two pages: Refunds (101, nested in 100), then Billing (100, in help center 11) |
| `GET /articles` | How refunds work (in 101, tag billing), Pricing plans (in 100), a draft the plugin must skip and Refunds for enterprise customers, whose `help_center_audience` is `restricted` and which it must leave out |
| `GET /teams` | Support (Ada and Grace, round robin, limit 10) and Escalations (no members) |
| `GET /tags` | billing, vip |
| `GET /data_attributes?model=conversation` | title, custom_attributes.order_id and an archived attribute the plugin must skip |
| `GET /ticket_types` | Bug report with two attributes out of order, and an archived type the plugin must skip |

`fixture/remove` drops Pricing plans from the article list. `fixture/break` redescribes Pricing plans and drops
Escalations.

Source: Intercom's published OpenAPI description of the REST API 2.14,
https://github.com/intercom/Intercom-OpenAPI/blob/main/descriptions/2.14/api.intercom.io.yaml,
and its 2.16 for `/articles`. The bodies carry the
fields its schemas list for each object (`admin_with_app`, `admin_list`, `help_center_list`, `collection_list`,
`article_list`, `team_list`, `tag_list`, `data_attribute_list`, `ticket_type_list`) and its error shape
`{type: error.list, errors: [{code, message}]}`. Check these when updating the fake.
