The Slack plugin catalogues a Slack workspace and its channels, and gives Marmot tasks tools to post messages and reports to those channels, such as "get today's sales figures and send them to #sales". It never reads message content in discovery and never touches a direct message: it lists public channels, and private ones the app was added to, and the tools only post, and delete what they posted.

| Asset | Name | What it carries |
| --- | --- | --- |
| Workspace | Its name | Team id, URL |
| Channel | `#name` | Channel id, topic, purpose (its description), member count, whether it is private, archived, the general channel or shared with another organisation, when it was created, URL |

Each workspace `CONTAINS` its channels. Archived channels are skipped by default.

## Connected

On a Marmot with a Slack chat connection (Settings, Connections), choose the connection when adding the source. Marmot sets `token` to the connection's bot token before each run, renewing it first when the app rotates tokens; the plugin never sees the connection itself.

## Bot token

Without a connection, create a Slack app at <https://api.slack.com/apps>, add the bot scopes below, install it and set `token` to its Bot User OAuth Token (`xoxb-...`). Invite the app to each channel it should post in.

| Bot scope | Needed for |
| --- | --- |
| `channels:read` | Listing public channels |
| `chat:write` | `send_message` and `post_report`, and deleting their posts |
| `groups:read` | Optional: private channels the app was added to, with `include_private` |
| `channels:history`, `groups:history` | Optional: lets `delete_message` keep a plain message's text, so a delete can be undone |

```yaml
token: "${SLACK_BOT_TOKEN}"
include_channels:
  - "sales"
  - "team-*"
skip_archived: true
```

## Settings

| Setting | Default | What it does |
| --- | --- | --- |
| `token` | required without a connection | The app's bot token |
| `include_channels` | all | Only channels whose name matches one of these patterns (`*`, `?`, `[...]`) |
| `exclude_channels` | none | Skip channels whose name matches one of these patterns |
| `include_private` | false | Catalogue, and let tools post to, the private channels the app is in. Needs `groups:read` |
| `skip_archived` | true | Leave archived channels out of the catalogue |

## Tools

Tasks use these through Marmot's tool executor, built in to Marmot by default. Each is a bounded write (risk 1): Marmot's default policy needs one person's approval for every post, and the Tools page can limit `channel` to an allow-list such as `#sales`.

| Tool | What it does | Undone by |
| --- | --- | --- |
| `send_message` | Posts markdown `text` to `channel`, with a header when `title` is given and a link to `url` | `delete_message` |
| `post_report` | Posts a report: a `title` header, a markdown `body` and optional `fields`, one `Name: value` per line, at most 25 | `delete_message` |
| `delete_message` | Deletes a message one of the two posted | `send_message`, for a plain message the app can read |

- Channels are named with their `#`, so an allow-list reads as people know them. A post goes only to an unarchived channel the pipeline's channel settings keep. The plan warns when the app is not in the channel yet.
- Nothing posted pings anyone: `<`, `>` and `&` are escaped, so text cannot mention @channel, a person or a group, or hide a link. Markdown links, bold and headings are turned into Slack's own markup.
- Every post carries a footer naming the task run that sent it, and the same in the message's metadata.
- `delete_message` takes the receipt the post returned, an HMAC of the channel and message keyed by the bot token, so it cannot delete anyone else's message or Marmot's own notifications. After the app's token rotates, older posts must be deleted by hand.
- No tool reads or posts to a direct message: channel ids starting `D` are refused, and conversations Slack marks as direct are too.
- Plugin tool parameters are capped at 1024 bytes each, so a report's body and fields are 1024 bytes each.
