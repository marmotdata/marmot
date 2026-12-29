The Zulip plugin catalogues a Zulip organization and the channels in it, the organization containing each channel, and gives Marmot tools to post messages and reports to those channels, such as "get today's sales figures and send them to #sales". A trigger can start a task when someone mentions the bot or uses a keyword in a watched channel.

## Supported versions

Zulip Cloud and Zulip Server 10.0 or later.

## Before you start

Create a generic bot under Personal settings, Bots, and copy its email address and API key. Subscribe the bot to each channel it should catalogue or post in: the plugin sees only the channels the bot is subscribed to, even when the bot is an administrator.

The bot needs no extra permissions to read its channels and to post. To delete what it posted, the organization's settings must let members delete their own messages (Organization settings, Organization permissions, "Who can delete their own messages"), and the deletion time limit there also applies to the bot. Posts go only to the channels listed under **Channels** in the pipeline's **Tools** settings (`tools.channels`), which is empty unless you set it, for example `#sales`.

## What is read

Discovery reads the organization's name and address and the bot's channel list only, never a message, a direct message, a subscriber list or an email address. For people it keeps one thing: the display name of whoever created each channel. Topics are not catalogued, and subscriber counts are left out because they change all the time.

The trigger reads new messages in the channels it watches, never direct messages, and passes a matching message's text to the task as untrusted detail. Tools never post to a direct message, break every @-mention, @**all** and the other wildcard mentions included, so nothing they post notifies anyone, and add a footer naming the task run, chat turn or MCP call. Posts go under the topic the task names, or Marmot. A delete needs the receipt the post returned and works only on the bot's own messages, so it cannot remove anyone else's message. Each tool parameter is capped at 1024 bytes, so a report's body and each field are too.
