The Mattermost plugin catalogues the teams on a Mattermost server and the channels in them, each team containing its channels, and gives Marmot tools to post messages and reports to those channels, such as "get today's sales figures and send them to #sales". A trigger can start a task when someone mentions the account or uses a keyword in a watched channel.

## Before you start

Create a bot account under System Console, Integrations, Bot Accounts (turn on bot account creation there first), and copy its access token. A personal access token of an ordinary account works too, once personal access tokens are enabled under Integration Management. Add the account to each team and channel it should catalogue or post in: the plugin sees only the channels the account belongs to.

The account needs no extra permissions to read its teams and channels, to post, and to delete its own posts. Posts go only to the channels listed under **Channels** in the pipeline's **Tools** settings (`tools.channels`), which is empty unless you set it, for example `acme/#sales`.

## What is read

Discovery reads the team and channel lists only, never a message, a member list or a direct or group message. For people it keeps one thing: the display name of whoever created each channel. Member counts are left out because they change all the time.

The trigger reads new posts in the channels it watches, and passes a matching post's text to the task as untrusted detail. Tools never post to a direct or group message, break every @-mention so nothing they post notifies anyone, and add a footer naming the task run, chat turn or MCP call. A delete needs the receipt the post returned and works only on the account's own posts, so it cannot remove anyone else's message. Each tool parameter is capped at 1024 bytes, so a report's body and each field are too.
