# slack

The fake is the stack's HTTPS proxy (`fakes/proxy`), serving WireMock mappings for `slack.com`. The plugin has no
base-URL setting, so it reaches the fake through `HTTPS_PROXY`.

| File | What |
|---|---|
| `fixture/mappings/slack.json` | `POST /api/auth.test`, and `GET /api/conversations.list` over two pages joined by `response_metadata.next_cursor` |
| `fixture/remove/slack.json` | page 2 with no channels, so `#data-eng` disappears (higher priority) |
| `fixture/break/slack.json` | page 1 with `general` renamed and `random` dropped (P2-27) |
| `fixture/tools/slack.json` | the tool and trigger calls: `conversations.list` with archived channels, `chat.postMessage` to `#general` matching the exact body (`@here` broken by a word joiner, `<!channel>` escaped, the run's footer and the metadata), `conversations.info`, the delete plan's `conversations.history` read with the post's metadata, `chat.delete`, and the trigger's history reads: the newest message, then Ada's keyword message, the app's own post and a channel join after it |

Every mapping matches the `Authorization: Bearer xoxb-e2e-token` header. The list mappings also match the exact
`types`, `limit`, `exclude_archived` and `cursor` the plugin sends. The test fails if the plugin calls any endpoint
not listed here. The tools and the `message_posted` trigger run over the plugin protocol through `fixture/toolcall`,
and the test reads the post and the delete the fake received from the proxy's request journal.

Source: the Slack Web API method reference below. Check these pages when updating the fake. Slack publishes no maintained OpenAPI description:
the `slackapi/slack-api-specs` OpenAPI 2.0 file (`web-api/slack_web_openapi_v2.json`) is archived, and its
`chat.postMessage`, `chat.delete`, `conversations.history` and `conversations.info` operations were used for the
parameter names; `metadata` and `include_all_metadata` are newer than that file and follow the method pages, as
do the response shapes.

- https://api.slack.com/methods/auth.test
- https://api.slack.com/methods/conversations.list and the conversation object, https://api.slack.com/types/conversation
- https://api.slack.com/docs/pagination (cursor pagination)
- https://api.slack.com/methods/chat.postMessage, https://api.slack.com/methods/chat.delete
- https://api.slack.com/methods/conversations.history, https://api.slack.com/methods/conversations.info
- https://api.slack.com/reference/metadata (message metadata) and https://api.slack.com/reference/surfaces/formatting (escaping)
