The Rocket.Chat plugin catalogues a Rocket.Chat workspace, its teams and the channels in them. The workspace contains each team, each team contains its channels, and the workspace contains the channels that belong to no team. It also gives Marmot tools to post messages and reports to those channels, such as "get today's sales figures and send them to #sales". A trigger can start a task when someone mentions the bot or uses a keyword in a watched channel.

## Supported versions

Self-hosted and cloud-hosted workspaces running Rocket.Chat 9.1 or later.

## Before you start

Create a user for Marmot under Administration, Workspace, Users, with the `bot` and `user` roles. Sign in as that user, open My Account, Personal Access Tokens, add a token, and copy the token and the user ID shown with it. Add the user to each team, channel and private group it should catalogue or post in: the plugin sees only the rooms the user belongs to, even when it is an administrator.

The user needs no extra permissions to read its teams and rooms and to post. To delete what it posted, message deleting must be allowed (Administration, Workspace, Settings, Message, "Allow Message Deleting"), and the time limit there also applies to the bot. Posts go only to the channels listed under **Channels** in the pipeline's **Tools** settings (`tools.channels`), which is empty unless you set it, for example `#sales`.

## What is read

Discovery reads the workspace's site name, address and version and the bot's team and room lists, never a message, a direct message, a member list or an email address. For people it keeps one thing: the display name of whoever created each team and channel. A team's main room is catalogued as the team, discussions are left out, and member and message counts are left out because they change all the time.

The trigger reads new messages in the channels it watches, never direct messages, and passes a matching message's text to the task as untrusted detail. Tools never post to a direct message, break every @-mention, @all and @here included, so nothing they post notifies anyone, and add a footer naming the task run, chat turn or MCP call. A delete needs the receipt the post returned and works only on the bot's own messages, so it cannot remove anyone else's message. Each tool parameter is capped at 1024 bytes, so a report's body and each field are too.
