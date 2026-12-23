---
title: Connect Slack
description: Create Marmot's Slack app, connect it with two tokens, ask in a direct message or a channel, let an agent report there and approve a change.
---

import Tabs from '@theme/Tabs';
import TabItem from '@theme/TabItem';
import { Steps, Step } from '@site/src/components/Steps';
import { ThemedImg } from '@site/src/components/ThemedImg';

# Connect Slack

Ask Marmot from Slack, in a direct message or by mentioning it in a channel. You create the Slack app from a link that fills in its settings. Marmot opens the connection to Slack and Slack never connects to Marmot, so the server needs no public address. [Marmot in Slack, Discord and Telegram](index.md) explains who sees which answers.

It works on Slack's free plan, where the app counts as one of the 10 a workspace can have.

## Before you start

- [Ask Marmot is set up](../Configure/ask-marmot.md) with a language model.
- You are an administrator in Marmot, or have a role that can manage chat (`chat:manage`).
- You can create and install apps in your Slack workspace, or someone there approves them for you.
- `server.encryption_key` is set, because Marmot stores the tokens encrypted. See the [configuration reference](../Configure/index.md#chat). A bot set in the configuration doesn't need it.
- The server can open HTTPS and WebSocket connections to `slack.com` and its subdomains on port 443.

## Connect the app

<Steps>
<Step title="Create the app in Slack">

1. In Marmot, open **Settings → Chat** and select **Connect Slack**.
2. Select **Open Slack**. Slack opens with the app's settings filled in.
3. Choose your workspace, look over the settings and create the app.

If Slack's form is empty, choose **From a manifest**. In Marmot, select **Copy manifest**, then paste it into Slack.

</Step>
<Step title="Install it and copy the bot token">

1. In the app's settings in Slack, open **Install App** and install the app to your workspace. Slack lists what the app may do, which includes seeing the people in the workspace. Marmot looks up only those who wrote in a thread it is asked about, to name them.
2. Open **OAuth & Permissions** and copy the **Bot User OAuth Token**, which starts with `xoxb-`.

</Step>
<Step title="Create the app token">

Slack doesn't create this token for you. Marmot uses it to open the connection that messages arrive on.

1. In the app's settings in Slack, open **Basic Information** and find **App-Level Tokens**.
2. Generate a token with the `connections:write` scope and copy it. It starts with `xapp-`.

</Step>
<Step title="Give Marmot both tokens">

<Tabs groupId="method" queryString>
  <TabItem value="ui" label="UI" default>

1. In **Settings → Chat**, paste the **Bot token** and the **App token**. Marmot checks them with Slack.
2. Select **Connect Slack**.

Check that Marmot found the right bot and workspace before you connect it:

<ThemedImg
  lightSrc="/img/chat-connect-slack-light.png"
  darkSrc="/img/chat-connect-slack-dark.png"
  alt="The Connect Slack form with three steps, both tokens pasted, the words Found marmot in Example and the Connect Slack button"
  size="dialog"
/>

  </TabItem>
  <TabItem value="config" label="Configuration">

Pass the tokens from the environment and restart Marmot:

```yaml
chat:
  connections:
    - provider: slack
      name: Work
      bot_token_env: SLACK_BOT_TOKEN
      app_token_env: SLACK_APP_TOKEN
```

[Set up chat bots in the configuration](../Configure/chat.md) has the same for Docker and Helm.

  </TabItem>
</Tabs>

Marmot never shows a token again. To change one, select **Replace token** in the menu on Slack's row.

</Step>
</Steps>

## Link your account and ask

Everyone who asks Marmot does this once:

1. In Slack, find **Marmot** under **Apps**, or search for it, and send it a message such as `hello`.
2. Select **Get a code** in its reply. Marmot opens and shows what to send. If you signed in a while ago, it asks you to confirm it's you first.
3. Copy the message and send it in the same direct message, outside a thread.
4. Ask something:

   ```text
   Which dashboards use the orders table?
   ```

Marmot shows the message to send like this:

<ThemedImg
  lightSrc="/img/chat-link-code-light.png"
  darkSrc="/img/chat-link-code-dark.png"
  alt="The Link Slack account panel with a message to send, slash marmot link and a code, a Copy button and the words Waiting for your message"
  size="dialog"
/>

Marmot answers in a thread under your message. Reply in the thread to go on. A new message outside it starts a new conversation.

## Answer in a channel

Marmot answers in a channel once the channel belongs to a team. The answers hold only what [every member of the team may see](index.md#who-sees-what).

1. In Slack, add the app to the channel:

   ```text
   /invite @Marmot
   ```

2. In Marmot, open **Settings → Chat** and select **Add channel**.
3. Choose the **Channel** and the **Team**. If nobody is in the team yet, select **Add me**.
4. Select **Add channel**.

The form also says who reads what Marmot posts there:

<ThemedImg
  lightSrc="/img/chat-add-channel-light.png"
  darkSrc="/img/chat-add-channel-dark.png"
  alt="The Add channel form with the channel data-help and the team Data, Answer questions asked here selected, and a note that everyone in the channel sees what Marmot posts there"
  size="dialog"
/>

Mention the bot in the channel to ask:

```text
@Marmot who owns the refunds table?
```

Marmot answers in a thread. Mention it again for each question in that thread, because Slack doesn't pass on the other messages. Marmot then [reads the thread](index.md#ask-about-a-thread), so you can write "is that right?" and it knows what was said.

To see whether Marmot can post there, select **Send test message** in the menu on the channel's row.

## Let an agent report to the channel

To post one agent's results, choose the channel under **Reports to** when you create or edit the agent. Everyone in the channel sees what it found. See [report to a chat channel](../create-an-agent.md#report-to-a-chat-channel).

To hear about all of the team's agents, turn on **Post agent updates** on the channel's row in **Settings → Chat**. These updates say that a run ended or that a change waits, and link to it.

## Approve a change

When a change waits for you, Marmot sends you a direct message with the whole plan. Read it and select **Approve**. In a channel, the change appears with a link to Marmot and can't be approved there. [Approve changes in chat](approvals-in-chat.md) says which changes are approved in Marmot instead.

## What the app may do in Slack

Marmot reads a thread only when someone mentions it there, and looks up the names of the people who wrote in that thread. It doesn't ask for email addresses. The app asks for these permissions:

| Scope | Why Marmot needs it |
| --- | --- |
| `app_mentions:read` | Hear messages that mention it |
| `im:history` | Hear direct messages sent to it |
| `chat:write` | Post, edit and remove its own messages |
| `commands` | Take the `/marmot` command |
| `channels:read` | List the public channels it is in |
| `groups:read` | List the private channels it is in |
| `channels:history` | Read a thread it is mentioned in, in a public channel |
| `groups:history` | Read a thread it is mentioned in, in a private channel |
| `users:read` | Show the names of the people who wrote in that thread |

Without the last three, Marmot works and answers without the thread or the names.

The app token has `connections:write`, which only opens the connection.

## Check that it worked

**Settings → Chat** shows the bot and its workspace on Slack's row, with no **Not connected** label. The bot answers when you send it a direct message.

## Troubleshooting

| What you see | What to do |
| --- | --- |
| **Marmot needs an encryption key first** | Set `server.encryption_key` and restart Marmot, or set the bot in the [configuration](../Configure/chat.md). |
| **This token should start with xoxb-** or **xapp-** | The tokens are swapped, or you copied another value. The bot token is under **OAuth & Permissions** and the app token under **Basic Information**. |
| `The app may not …` and the name of a scope | Add the scope in Slack under **OAuth & Permissions**, then install the app again. |
| Slack's row says **Not connected** with a reason | If Slack refused a token, replace it. If Slack can't be reached, allow outgoing connections to `slack.com` and its subdomains. |
| The channel isn't in the list | Invite the app to it in Slack, then select **Look again**. |
| `Marmot does not answer in that channel` | Add the channel in **Settings → Chat** and turn on **Answer questions**. |
| `I could not answer in that channel, because nobody is in its team.` | Add someone to the team. When you add a channel for an empty team, **Add me** does it. |
| The bot doesn't answer a mention in the channel | Look at your direct messages from the bot. It says there why, so that only you see it. |
| `That code is wrong or has expired.` | Make a new code. After 5 wrong tries, wait 10 minutes. |
| The bot doesn't answer in a thread | Mention it again in the thread. |
| `/marmot` fails inside a thread | Slack doesn't allow commands in threads. Send it in a direct message, outside a thread. |
| Messages have no link to Marmot | Set `server.root_url` to the address people use. |

## Next steps

- [Approve changes in chat](approvals-in-chat.md)
- [Create an agent](../create-an-agent.md) that reports to your channel
- [Set up chat bots in the configuration](../Configure/chat.md)
