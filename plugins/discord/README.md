The Discord plugin catalogues a Discord server and its channels, and gives Marmot tasks tools to post messages and reports to those channels, such as "get today's sales figures and send them to #sales". It never reads message content: discovery records what the channel list says, and the tools only post, and delete what they posted.

Each server contains its channels. Voice, stage and category channels are not catalogued; a channel's category is recorded on it.

A channel is private when a member with only the @everyone role cannot view it, worked out as Discord does: the role's own permissions on the server, then the channel's @everyone overwrite. Private channels are catalogued, and can be posted to, only with `include_private` on.

## Connected

On a Marmot with a Discord chat connection (Settings, Connections), choose the connection when adding the source. Marmot sets the bot token and server id from the connection before each run. Only connections made through your own Discord application can be used, because the bot token is that application's.

## Bot token

Without a connection, create an application at <https://discord.com/developers/applications>, add a bot, copy its token, invite the bot to your server and set `guild_id` to the server's id. The bot needs:

| Bot permission | Needed for |
| --- | --- |
| View Channels | Listing channels and posting |
| Send Messages | `send_message` and `post_report` |
| Embed Links | Titles, reports and their fields |
| Read Message History | Optional: lets `delete_message` keep the text, so a delete can be undone |

## Tools

Each tool is a bounded write: Marmot's default policy needs one person's approval for every post, and the Tools page can limit `channel` to an allow-list such as `#sales`.

- `send_message`: posts text to a channel, as an embed when a title is given.
- `post_report`: posts a report with a title, a markdown body and up to 25 fields.
- `delete_message`: deletes a message one of the two posted, using the receipt the post returned, so it cannot delete anyone else's message or Marmot's own notifications.

A post goes only to a text or announcement channel the pipeline's channel settings keep, and a name two channels share is refused. Nothing posted pings anyone, every post carries a footer naming the task run that sent it, and no tool touches direct messages. Each tool parameter is capped at 1024 bytes, so a report's body and each field are too.
