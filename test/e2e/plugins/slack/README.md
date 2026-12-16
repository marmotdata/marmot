# slack

The fake is the stack's HTTPS proxy (`fakes/proxy`), serving WireMock mappings for `slack.com`. The plugin has no
base-URL setting, so it reaches the fake through `HTTPS_PROXY`.

| File | What |
|---|---|
| `fixture/mappings/slack.json` | `POST /api/auth.test`, and `GET /api/conversations.list` over two pages joined by `response_metadata.next_cursor` |
| `fixture/remove/slack.json` | page 2 with no channels, so `#data-eng` disappears (higher priority) |
| `fixture/break/slack.json` | page 1 with `general` renamed and `random` dropped (P2-27) |

Every mapping matches the `Authorization: Bearer xoxb-e2e-token` header. The list mappings also match the exact
`types`, `limit`, `exclude_archived` and `cursor` the plugin sends. The test fails if the plugin calls any endpoint
not listed here.

Source: the Slack Web API method reference below. Check these pages when updating the fake. Slack publishes no maintained OpenAPI description:
the `slackapi/slack-api-specs` OpenAPI 2.0 file is archived. The response shapes follow the method pages.

- https://api.slack.com/methods/auth.test
- https://api.slack.com/methods/conversations.list and the conversation object, https://api.slack.com/types/conversation
- https://api.slack.com/docs/pagination (cursor pagination)
