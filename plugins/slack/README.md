The Slack plugin catalogues a Slack workspace and its channels, each workspace containing its channels, and gives Marmot tasks tools to post messages and reports to those channels, such as "get today's sales figures and send them to #sales". A trigger can start a task when someone mentions the app or uses a keyword in a watched channel. There is no lineage.

Discovery never reads message content and never touches a direct message: it lists public channels, and private ones the app was added to. The tools only post, and delete what they posted. Posts go only to the channels listed under **Channels** in the pipeline's **Tools** settings (`tools.channels`), which is empty unless you set it, for example `#sales`. The trigger reads new messages in the channels it watches and passes a matching message's text to the task as untrusted detail.

## Before you start

On a Marmot with a Slack chat connection (Settings, Connections), choose the connection when adding the source; Marmot sets the bot token before each run, renewing it first when the app rotates tokens.

Without a connection, create a Slack app at <https://api.slack.com/apps>, give it the bot scopes below, install it and paste its Bot User OAuth Token (`xoxb-...`). Invite the app to each channel it should post in or watch.

- `channels:read` to list public channels.
- `groups:read`, optional, for the private channels the app was added to.
- `chat:write`, only for the tools, to post and to delete what the tools posted.
- `channels:history`, and `groups:history` for private channels, for the trigger, and so a deleted plain message can be posted again to undo the delete.
