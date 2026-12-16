The Slack plugin catalogues a Slack workspace and its channels, and gives Marmot tasks tools to post messages and reports to those channels, such as "get today's sales figures and send them to #sales". It never reads message content in discovery and never touches a direct message: it lists public channels, and private ones the app was added to, and the tools only post, and delete what they posted. Each workspace `CONTAINS` its channels, and archived channels are skipped by default.

## Signing in

On a Marmot with a Slack chat connection (Settings, Connections), choose the connection when adding the source. Marmot sets `token` to the connection's bot token before each run, renewing it first when the app rotates tokens.

Without a connection, create a Slack app at <https://api.slack.com/apps>, add the bot scopes below, install it and set `token` to its Bot User OAuth Token (`xoxb-...`). Invite the app to each channel it should post in.

| Bot scope | Needed for |
| --- | --- |
| `channels:read` | Listing public channels |
| `chat:write` | `send_message` and `post_report`, and deleting their posts |
| `groups:read` | Optional: private channels the app was added to, with `include_private` |
| `channels:history`, `groups:history` | Optional: lets `delete_message` keep a plain message's text, so a delete can be undone |

## Tools

Each tool is a bounded write: Marmot's default policy needs one person's approval for every post, and the Tools page can limit `channel` to an allow-list such as `#sales`.

- `send_message` posts markdown text to a channel, with an optional title and link.
- `post_report` posts a report: a title, a markdown body and up to 25 `Name: value` fields.
- `delete_message` deletes a message one of the two posted. It takes the receipt the post returned, so it cannot delete anyone else's message or Marmot's own notifications. After the app's token rotates, older posts must be deleted manually.

A post goes only to an unarchived channel the pipeline's channel settings keep, never to a direct message. Nothing posted pings anyone: text cannot mention @channel, a person or a group, or hide a link. Every post carries a footer naming the task run that sent it. The body and each field of a report are capped at 1024 bytes.
