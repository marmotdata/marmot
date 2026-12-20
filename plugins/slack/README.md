The Slack plugin catalogues a Slack workspace and its channels, each workspace containing its channels, and gives Marmot tasks tools to post messages and reports to those channels, such as "get today's sales figures and send them to #sales". There is no lineage.

Discovery never reads message content and never touches a direct message: it lists public channels, and private ones the app was added to. The tools only post, and delete what they posted. Marmot's default policy needs one person's approval for every post, and the Tools page can limit the channel to an allow-list such as `#sales`.

## Before you start

On a Marmot with a Slack chat connection (Settings, Connections), choose the connection when adding the source; Marmot sets the bot token before each run, renewing it first when the app rotates tokens.

Without a connection, create a Slack app at <https://api.slack.com/apps>, give it the bot scopes below, install it and paste its Bot User OAuth Token (`xoxb-...`). Invite the app to each channel it should post in.

- `channels:read` to list public channels.
- `chat:write` to post, and to delete what the tools posted.
- `groups:read`, optional, for the private channels the app was added to.
- `channels:history` and `groups:history`, optional, so a deleted plain message can be posted again to undo the delete.
