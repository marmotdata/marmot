# discord

The fake is the stack's HTTPS proxy (`fakes/proxy`), serving WireMock mappings for `discord.com`. The plugin hard-codes
`https://discord.com/api/v10`, so it reaches the fake through `HTTPS_PROXY`.

| File | What |
|---|---|
| `fixture/mappings/discord.json` | `GET /api/v10/guilds/{guild.id}?with_counts=true`, `GET /api/v10/guilds/{guild.id}/channels` |
| `fixture/remove/discord.json` | the channel list without `data-eng` (higher priority) |
| `fixture/break/discord.json` | the guild renamed and the channel list without `questions` (P2-27: the break also drops an object) |
| `fixture/everyone-hidden/discord.json` | `TestDiscordEveryoneCannotView`: the @everyone role without VIEW_CHANNEL, and only `#general` allowing it by overwrite |
| `fixture/tools/discord.json` | the tool and trigger calls: `POST /channels/{general}/messages` matching the exact content (`@everyone` and `<@id>` broken by a word joiner, the run's footer) and an empty `allowed_mentions.parse`, `GET /channels/{general}` and the post for the delete plan, `DELETE` of the post, `GET /users/@me`, and the trigger's history reads: the newest message, then the bot's own post, Ada's keyword message and a join after it |

Both mappings match `Authorization: Bot e2e-bot-token`. The channel list covers these cases:

- a category;
- text channels, one inside the category;
- a voice channel;
- a channel hidden from `@everyone` by a VIEW_CHANNEL deny;
- an announcement channel and a forum.

The guild carries its @everyone role (id = guild id) with Discord's default permissions, which include VIEW_CHANNEL, because `GuildWithCountsResponse.roles` always holds it (audit B5, 2026-12-08). `TestDiscordEveryoneCannotView` serves a server whose @everyone role lacks View Channels; Discord computes channel visibility from that role first and the channel overwrite second, so the plugin, which reads only the overwrite's deny, fails it.

The test fails if the plugin calls any endpoint not listed here. The tools and the `message_posted` trigger run over the
plugin protocol through `fixture/toolcall`, and the test reads the post and the delete the fake received from the
proxy's request journal.

Source: Discord's OpenAPI 3.1 description, https://github.com/discord/discord-api-spec (`specs/openapi.json`, API v10 preview, main, read 2026-12-08, and for the message endpoints 2026-12-21: `GET`/`POST /channels/{channel_id}/messages` with `after` and `limit`, `GET`/`DELETE /channels/{channel_id}/messages/{message_id}`, `GET /users/@me`).
Check these when updating the fake. The object shapes come from the reference pages:

- https://discord.com/developers/docs/resources/guild#get-guild
- https://discord.com/developers/docs/resources/guild#get-guild-channels
- https://discord.com/developers/docs/resources/channel#channel-object
- https://discord.com/developers/docs/resources/message (the message object, allowed mentions, message types)
- https://docs.discord.com/developers/topics/permissions (VIEW_CHANNEL is 1 << 10; permissions start from the @everyone role, then the channel's overwrites)
