---
title: Connect Discord
description: Create a Discord bot for Marmot, add it to your server, ask it in a direct message or a channel and see which permissions it needs.
---

import Tabs from '@theme/Tabs';
import TabItem from '@theme/TabItem';
import { Steps, Step } from '@site/src/components/Steps';

# Connect Discord

Ask Marmot from Discord, in a direct message or by mentioning it in a channel. You make a bot in Discord and give Marmot its token. Marmot opens the connection to Discord and Discord never connects to Marmot, so the server needs no public address. [Marmot in Slack, Discord and Telegram](index.md) explains who sees which answers.

## Before you start

- [Ask Marmot is set up](../Configure/ask-marmot.md) with a language model.
- You are an administrator in Marmot, or have a role that can manage chat (`chat:manage`).
- You can manage the Discord server you want to add the bot to.
- `server.encryption_key` is set, because Marmot stores the token encrypted. See the [configuration reference](../Configure/index.md#chat). A bot set in the configuration doesn't need it.
- The server can open HTTPS and WebSocket connections to `discord.com` and `*.discord.gg` on port 443.

## Connect the bot

Make a Discord application for Marmot alone and add its bot to one server. Another program using the same bot would get in the way of Marmot's commands and messages.

<Steps>
<Step title="Create the bot in Discord">

1. In Marmot, open **Settings → Chat** and select **Connect Discord**.
2. Select **Open developer portal**, then **New Application**, and give it the name people should see, such as `Marmot`.
3. Open the application's **Bot** page, select **Reset Token** and copy the token.

Leave the privileged intents off, because Marmot doesn't use them.

</Step>
<Step title="Give Marmot the token">

<Tabs groupId="method" queryString>
  <TabItem value="ui" label="UI" default>

Paste the token into **Bot token**. Marmot checks it with Discord.

  </TabItem>
  <TabItem value="config" label="Configuration">

Pass the token from the environment and restart Marmot:

```yaml
chat:
  connections:
    - provider: discord
      name: Community
      bot_token_env: DISCORD_BOT_TOKEN
```

The bot must already be in your server, so add it with Discord's own invite link first. [Set up chat bots in the configuration](../Configure/chat.md) has the same for Docker and Helm.

  </TabItem>
</Tabs>

</Step>
<Step title="Add the bot to your server">

1. In **Settings → Chat**, select **Add to a server**. Discord opens with the permissions filled in.
2. Choose your server and authorise the bot.
3. Back in Marmot, select **Check again**, then **Connect Discord**.

</Step>
</Steps>

## Link your account and ask

Everyone who asks Marmot does this once:

1. In Discord, select the bot in your server's member list and send it a message such as `hello`.
2. Select **Get a code** in its reply. Marmot opens and shows the code. If you signed in a while ago, it asks you to confirm it's you first.
3. In the same direct message, enter `/marmot link` and give it the code.
4. Ask your question there.

A direct message is one conversation. It starts anew after 12 hours without a message, or when you enter `/marmot new`.

## Answer in a channel

Marmot answers in a channel once the channel belongs to a team. The answers hold only what [every member of the team may see](index.md#who-sees-what).

1. In Marmot, open **Settings → Chat** and select **Add channel**.
2. Choose the **Channel** and the **Team**. If nobody is in the team yet, select **Add me**.
3. Select **Add channel**.

Mention the bot in the channel to ask:

```text
@Marmot who owns the refunds table?
```

Reply to its answer to go on. Leave the mention on in the reply, because Discord hides the text of a message that doesn't mention the bot.

The channel can also hear from [agents](index.md#agents-in-a-channel). Changes are [approved in a direct message](approvals-in-chat.md).

## What the bot may do in Discord

The invite link asks for these permissions:

| Permission | Why Marmot needs it |
| --- | --- |
| **View Channels** | Hear a mention and list the channels it can post to |
| **Send Messages** | Answer |
| **Send Messages in Threads** | Answer in a thread |
| **Embed Links** | Show results and changes as cards |
| **Read Message History** | Answer as a reply, and find questions sent while Marmot restarted |

## Check that it worked

**Settings → Chat** shows the bot and its server on Discord's row, with no **Not connected** label. The bot answers when you send it a direct message.

## Troubleshooting

| What you see | What to do |
| --- | --- |
| `Add the bot to your server with the invite link.` | Select **Add to a server**, then **Check again**. |
| `The bot is in 2 servers.` | Remove it from the other servers, or make a bot for this Marmot alone. |
| `Turn off Requires OAuth2 Code Grant` | Turn it off on the application's **Bot** page. |
| `Clear the Interactions Endpoint URL` | Another program receives the bot's commands. Remove the URL on **General Information**, or make a new application. |
| `Give the bot's role in … these permissions` | Give the role what is listed, in the server's settings. |
| The channel isn't in the list | Let the bot view the channel and send messages in it, then select **Look again**. |
| Someone gets no direct message from the bot | Ask them to allow direct messages from members of the server in their Discord privacy settings. |

## Limitations

- A message sent while no Marmot server is running is answered when one starts within 10 minutes. If you sent several, the first is. After 10 minutes, or when it was your first question since you linked your account, send it again.
- Anyone with the invite link can add the bot to another server while **Public Bot** is on. Marmot ignores servers you didn't connect. Turn it off on the **Bot** page.

## Next steps

- [Approve changes in chat](approvals-in-chat.md)
- [Create an agent](../create-an-agent.md) that reports to your channel
