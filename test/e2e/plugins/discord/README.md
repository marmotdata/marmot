# discord

The fake is the stack's HTTPS proxy (`fakes/proxy`), serving WireMock mappings for `discord.com`. The plugin hard-codes
`https://discord.com/api/v10`, so it reaches the fake through `HTTPS_PROXY`.

| File | What |
|---|---|
| `fixture/mappings/discord.json` | `GET /api/v10/guilds/{guild.id}?with_counts=true`, `GET /api/v10/guilds/{guild.id}/channels` |
| `fixture/remove/discord.json` | the channel list without `data-eng` (higher priority) |
| `fixture/break/discord.json` | the guild renamed |

Both mappings match `Authorization: Bot e2e-bot-token`. The channel list covers these cases:

- a category;
- text channels, one inside the category;
- a voice channel;
- a channel hidden from `@everyone` by a VIEW_CHANNEL deny;
- an announcement channel and a forum.

The test fails if the plugin calls any endpoint not listed here.

Source: Discord's OpenAPI 3.1 description, https://github.com/discord/discord-api-spec (`specs/openapi.json`, API v10).
Check these when updating the fake. The object shapes come from the reference pages:

- https://discord.com/developers/docs/resources/guild#get-guild
- https://discord.com/developers/docs/resources/guild#get-guild-channels
- https://discord.com/developers/docs/resources/channel#channel-object
- https://discord.com/developers/docs/topics/permissions (VIEW_CHANNEL is 1 << 10)
