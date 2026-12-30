---
title: Connect Telegram
description: Make a Telegram bot for Marmot with BotFather, ask it in a private chat or a group and find out which messages it receives.
---

import Tabs from '@theme/Tabs';
import TabItem from '@theme/TabItem';
import { Steps, Step } from '@site/src/components/Steps';

# Connect Telegram

Ask Marmot from Telegram, in a private chat or in a group. You make a bot with BotFather, Telegram's own account for making bots, and give Marmot its token. Marmot connects to Telegram and asks for new messages. Telegram never connects to Marmot, so the server needs no public address. [Marmot in Slack, Discord and Telegram](index.md) explains who sees which answers.

## Before you start

- [Ask Marmot is set up](../Configure/ask-marmot.md) with a language model.
- You are an administrator in Marmot, or have a role that can manage chat (`chat:manage`).
- You have a Telegram account.
- `server.encryption_key` is set, because Marmot stores the token encrypted. See the [configuration reference](../Configure/index.md#chat). A bot set in the configuration doesn't need it.
- The server can open HTTPS connections to `api.telegram.org` on port 443.

## Connect the bot

Make a new bot for Marmot. Telegram gives a bot's messages to one program only.

<Steps>
<Step title="Make the bot in Telegram">

1. In Marmot, open **Settings → Chat** and select **Connect Telegram**.
2. Select **Open BotFather** and send it `/newbot`.
3. Give the bot a name, then a username that ends in `bot`.
4. Copy the token BotFather replies with. It is the long line with a colon in it.

</Step>
<Step title="Give Marmot the token">

<Tabs groupId="method" queryString>
  <TabItem value="ui" label="UI" default>

1. Paste the token into **Bot token**. Marmot checks it with Telegram and shows the bot it found.
2. Select **Connect Telegram**.

  </TabItem>
  <TabItem value="config" label="Configuration">

Pass the token from the environment and restart Marmot:

```yaml
chat:
  connections:
    - provider: telegram
      name: Home
      bot_token_env: TELEGRAM_BOT_TOKEN
```

[Set up chat bots in the configuration](../Configure/chat.md) has the same for Docker and Helm.

  </TabItem>
</Tabs>

</Step>
</Steps>

## Link your account and ask

Everyone who asks Marmot does this once:

1. In Telegram, search for the bot's username, open it and select **Start**.
2. Select **Get a code** in its reply. Marmot opens and shows a link. If you signed in a while ago, it asks you to confirm it's you first.
3. Open the link, then select **Start** and **Link** in Telegram. You can also send the code to the bot:

   ```text
   /start <code>
   ```

4. Send the bot your question.

A private chat is one conversation. It starts anew after 12 hours without a message, or when you send `/new`.

## Answer in a group

Marmot answers in a group once the group belongs to a team. The answers hold only what [every member of the team may see](index.md#who-sees-what).

1. In Telegram, add the bot to the group. It doesn't need to be an administrator there.
2. In Marmot, open **Settings → Chat** and select **Add channel**. Telegram has no list of a bot's groups, so a group appears once the bot has been added while connected.
3. Choose the **Channel** and the **Team**. If nobody is in the team yet, select **Add me**.
4. Select **Add channel**.

Ask in the group with `/ask`:

```text
/ask who owns the refunds table?
```

Reply to the bot's answer to go on. Telegram may not pass on a message that only mentions the bot by its username, so use `/ask` or a reply.

A bot that is an administrator of the group receives every message in it. Marmot drops those that aren't for the bot without reading them.

The group can also hear from [agents](index.md#agents-in-a-channel). Changes are [approved in a private chat](approvals-in-chat.md).

## Commands

The bot takes these commands:

| Command | What it does |
| --- | --- |
| `/ask <question>` | Asks Marmot |
| `/start <code>` | Links your account |
| `/unlink` | Stops linking your account |
| `/new` | Starts a new conversation |
| `/help` | Says what the bot does |

## Check that it worked

**Settings → Chat** shows the bot on Telegram's row, with no **Not connected** label. The bot answers when you send it a message in a private chat.

## Troubleshooting

| What you see | What to do |
| --- | --- |
| `Something else receives this bot's messages through a webhook` | Make a new bot for Marmot, or remove the webhook in the other program. |
| The group isn't in the list | Remove the bot from the group and add it again. |
| The bot can't be added to a group | Allow groups for the bot in BotFather. |
| The bot doesn't answer a mention in a group | Use `/ask` or reply to one of its messages. |
| The bot misses messages or answers only some | Another program uses the same token. Ask BotFather for a new one and replace it in **Settings → Chat**. |
| Someone gets no message from the bot | Ask them to open the bot in Telegram and select **Start**. A bot can't write to a person first. |

## Next steps

- [Approve changes in chat](approvals-in-chat.md)
- [Create an agent](../create-an-agent.md) that reports to your group
