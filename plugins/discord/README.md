The Discord plugin catalogues a Discord server and its channels, and gives Marmot tasks tools to post messages and reports to those channels, such as "get today's sales figures and send them to #sales". Each server contains its channels; voice, stage and category channels are not catalogued, and a channel's category is recorded on it.

It never reads message content: discovery records what the channel list says, and the tools only post, and delete what they posted. No tool touches direct messages.

## Before you start

Create an application at <https://discord.com/developers/applications>, add a bot, copy its token and invite the bot to your server. The bot needs View Channels to list channels and post, Send Messages to post, and Embed Links for titles, reports and their fields. Read Message History is optional: it lets a delete keep the text, so the delete can be undone.

On a Marmot with a Discord chat connection, choose the connection when adding the source instead, and Marmot sets the bot token and server ID from it before each run. Only connections made through your own Discord application can be used, because the bot token is that application's.

## Limits

A channel is private when a member with only the @everyone role cannot view it, worked out as Discord does: the role's own permissions on the server, then the channel's @everyone overwrite. Private channels are catalogued, and can be posted to, only when you turn them on, and their names are then visible to anyone who can read the catalog.

Nothing posted pings anyone, and every post carries a footer naming the task run that sent it. A delete needs the receipt the post returned, so it cannot remove anyone else's message or Marmot's own notifications. Each tool parameter is capped at 1024 bytes, so a report's body and each field are too.
