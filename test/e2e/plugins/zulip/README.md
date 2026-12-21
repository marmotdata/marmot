# zulip

The fake is the stack's HTTPS proxy (`fakes/proxy`), serving WireMock mappings for `https://acme.zulipchat.com/api/v1`.
The pipeline's `url` is that address and the plugin reaches it through `HTTPS_PROXY`. Every mapping matches HTTP basic
auth `marmot-bot@acme.zulipchat.com` / `e2e-zulip-api-key`.

Tier C, measured on 2026-12-21: the official `docker-zulip` stack (`ghcr.io/zulip/zulip-server:13.5-0` with
`zulip/zulip-postgresql:14`, RabbitMQ, Redis and memcached) is five containers, 1.45 GB to download and 3.5 GB of
images on disk. It answered `/api/v1/server_settings` 47 seconds after start and then held about 4.8 GB resident, 4.5 GB
of it in the Zulip container, so the test uses a fake instead.

| Mapping | What it answers |
|---|---|
| `fixture/mappings` `GET /server_settings` | Acme Corp at `https://acme.zulipchat.com/`, with a realm description holding a trap email |
| `fixture/mappings` `GET /users/me` | the bot, user 50 |
| `fixture/mappings` `GET /users/me/subscriptions?include_subscribers=false` | sales (two-line description, created by 8), general chat (web-public, no creator), leadership (private, created by 9), old launch (archived) and doomed; each carries a subscriber list anyway |
| `fixture/mappings` `GET /users/8`, `/users/9` | Ada Lovelace and Grace Hopper, with emails, delivery emails, time zones and a phone number in profile data, none of which may reach the catalog |
| `fixture/tools` `POST /messages` | the post to sales under Daily sales, matching the exact form: `@**all**` broken by a word joiner and the run footer added; a v4 UUID Idempotency-Key |
| `fixture/tools` `GET /messages/7001`, `DELETE /messages/7001` | the bot's post, read back as raw markdown and deleted |
| `fixture/tools` `GET /messages/7002` | a direct message the bot sent, with text `E2E-TRAP-DM`; there is no delete mapping for it |
| `fixture/remove` | the subscriptions without doomed |
| `fixture/break` | the subscriptions with sales described differently |

`fixture/mappings` maps no `/messages` endpoint, so a discovery that read a message would hit the proxy's catch-all and
fail `RequireAllMatched`. The `message_posted` trigger has no OSS harness path; its unit tests cover it.

Source: endpoint paths, parameters and response shapes follow Zulip's published OpenAPI description,
https://github.com/zulip/zulip/blob/b14d41cfb73a407c7e38164399c7ff2ecdc8c940/zerver/openapi/zulip.yaml (Apache-2.0):
`get-server-settings`, `get-own-user`, `get-subscriptions` with the `Subscription` schema, `get-user`, `send-message`,
`get-message` and `delete-message`, and the `RateLimitedError` response. Check it when updating the fake.
