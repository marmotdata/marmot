The Discord plugin catalogues a Discord server and its channels, and gives Marmot tasks tools to post messages and reports to those channels, such as "get today's sales figures and send them to #sales". It never reads message content: discovery records what the channel list says, and the tools only post, and delete what they posted.

| Asset | Name | What it carries |
| --- | --- | --- |
| Server | Its name | Server id, approximate member count, preferred locale, URL |
| Channel | `#name` | Channel id, kind (text, announcement, forum or media), category, topic, whether it is private, whether it is age-restricted, URL |

Each server `CONTAINS` its channels. Voice, stage and category channels are not catalogued; a channel's category is recorded on it. Discord has no archived channels, so there is nothing to skip there.

## Connected

On a Marmot with a Discord chat connection (Settings, Connections), choose the connection when adding the source. Marmot sets `token` to the connection's bot token, and `guild_id` to the server the connection was installed in, before each run; the plugin never sees the connection itself. Only connections made through your own Discord application can be used, because the bot token is that application's.

## Bot token

Without a connection, create an application at <https://discord.com/developers/applications>, add a bot, copy its token into `token`, invite the bot to your server and set `guild_id` to the server's id.

| Bot permission | Needed for |
| --- | --- |
| View Channels | Listing channels and posting |
| Send Messages | `send_message` and `post_report` |
| Embed Links | Titles, reports and their fields |
| Read Message History | Optional: lets `delete_message` keep the text, so a delete can be undone |

```yaml
token: "${DISCORD_BOT_TOKEN}"
guild_id: "123456789012345678"
include_channels:
  - "sales"
  - "team-*"
```

## Settings

| Setting | Default | What it does |
| --- | --- | --- |
| `token` | required without a connection | The application's bot token |
| `guild_id` | required without a connection | The server to catalogue and post to |
| `include_channels` | all | Only channels whose name matches one of these patterns (`*`, `?`, `[...]`) |
| `exclude_channels` | none | Skip channels whose name matches one of these patterns |
| `include_private` | false | Catalogue, and let tools post to, channels hidden from @everyone |

## Tools

Tasks use these through Marmot's tool executor, built in to Marmot by default. Each is a bounded write (risk 1): Marmot's default policy needs one person's approval for every post, and the Tools page can limit `channel` to an allow-list such as `#sales`.

| Tool | What it does | Undone by |
| --- | --- | --- |
| `send_message` | Posts `text` to `channel`, as an embed when `title` is given, linked to `url` | `delete_message` |
| `post_report` | Posts a report: `title`, a markdown `body` and optional `fields`, one `Name: value` per line, at most 25 | `delete_message` |
| `delete_message` | Deletes a message one of the two posted | `send_message`, for a plain message the bot can read |

- Channels are named with their `#`, so an allow-list reads as people know them. A post goes only to a text or announcement channel the pipeline's channel settings keep; a name two channels share is refused.
- Nothing posted pings anyone: every message is sent with no allowed mentions, whatever the text says.
- Every post carries a footer naming the task run that sent it.
- `delete_message` takes the receipt the post returned, an HMAC of the channel and message keyed by the bot token, so it cannot delete anyone else's message or Marmot's own notifications.
- No tool reads or posts to a direct message.
- Plugin tool parameters are capped at 1024 bytes each, so a report's body and fields are 1024 bytes each.
