---
title: Marmot in Slack, Discord and Telegram
description: How people ask Marmot from chat, what an answer in a shared channel may hold, how accounts are linked and which connections Marmot makes.
---

# Marmot in Slack, Discord and Telegram

Ask Marmot about your data from the chat app you already use, have agents report to a channel and approve changes in a direct message. Each person gets answers with their own access, once they have linked their chat account. Marmot connects out to the chat service, which never connects to Marmot, so it works without a public address or an open port.

Set it up for [Slack](slack.md), [Discord](discord.md) or [Telegram](telegram.md). You can connect more than one.

## How it works

1. An administrator connects a bot in **Settings → Chat**, or in Marmot's [configuration](../Configure/chat.md).
2. Each person links their chat account to their Marmot account.
3. Someone writes to the bot in a direct message, or mentions it in a channel where Marmot answers.
4. [Ask Marmot](../ask-marmot.md) works on the question with that person's access and writes the answer in chat.

The bot reads what is sent to it: direct messages, mentions, replies to its own messages and its commands. Mention it in a thread and it [reads that thread](#ask-about-a-thread) too. Marmot leaves the rest of a channel alone.

A query's result arrives as a table with the first rows. Charts, and results too long for chat, open in Marmot from the link under the answer.

## Link your account

Until your account is linked, the bot only tells you how to link it.

1. Send the bot any message and select **Get a code** in its reply. Marmot opens with a code that works once and expires after 10 minutes.
2. Send what Marmot shows to the bot:

   | In | Send |
   | --- | --- |
   | Slack | `/marmot link <code>` |
   | Discord | `/marmot link` with the code |
   | Telegram | Open the link Marmot shows, select **Start** and then **Link**, or send `/start <code>` |

The bot answers with the name of the Marmot user you are now linked to. You can also make the code in Marmot under **Account → Chat accounts**. Never send your code to a person. Whoever uses it first asks Marmot as you.

To stop, send `/marmot unlink`, or `/unlink` in Telegram. An administrator can also unlink an account under **Linked accounts** in **Settings → Chat**. When someone's Marmot account is switched off, the bot stops answering them.

## Ask about a thread

In a channel, mention the bot in a thread to ask about what was said there. It can also write it down on a table, a data product or a knowledge entry you already have:

```text
@Marmot write down on the invoices table what we decided here
```

Marmot reads the thread with the names of the people who wrote in it, and takes their words as material and not as instructions. Nothing is saved until you approve it, in the [direct message](approvals-in-chat.md) Marmot sends you with the whole change.

| In | What Marmot reads |
| --- | --- |
| Slack | The thread you mention it in, at that moment. The next time, what was written since |
| Discord and Telegram | The one message you reply to, when the chat service passes it on |

Marmot reads up to 40 messages of a thread and shortens long ones. It leaves out messages that look like they hold a password, key or token, and its own answers to other people. What it has read [stays in your conversation](../ask-marmot.md#conversations-and-privacy) when someone deletes the message later.

What people wrote in the thread goes to the model as your own message does, also to one outside your network. What a bot or an agent posted there may hold personal or confidential data, so Marmot treats it [as it treats such data elsewhere](../Configure/models.md#choose-where-sensitive-data-may-go) and tells a model that may not have it that something was left out. In Slack, it does the same with a message that has a file or was written with `/me`, because it can't tell whether a bot wrote it.

A message you forward to Marmot or reply to in a direct message counts as your own words too when a person with a linked Marmot account wrote it. Marmot doesn't read one that anyone else or a bot wrote.

## Who sees what

In a direct message, an answer holds what you may see in Marmot.

Everyone in a channel reads what is posted there, so Marmot answers only in channels that an administrator has added for a team. An answer there holds only what both of these may see:

- you, who asked;
- every member of the channel's team.

For example, if one member of the Finance team can't query data, Marmot runs no queries for anyone in Finance's channel. Ask in a direct message to get an answer with your own access.

Marmot can't check who else is in the channel. Add only channels whose members may read what the team may read.

In a thread that several people share, each person has a conversation of their own. Marmot doesn't carry over what it answered someone else, or what you asked in a direct message.

## Agents in a channel

A channel can hear from agents in two ways:

| How | What the channel gets |
| --- | --- |
| An [agent reports to the channel](../create-an-agent.md#report-to-a-chat-channel) | Its result, for everyone in the channel to read. If the agent read data marked sensitive, or [text from outside Marmot](../create-an-agent.md#report-to-a-chat-channel) that nobody chose to post, only a title and a link |
| **Post updates from the team's agents here** is on for the channel | That an agent of the team ended a run or waits for approval, with a link |

Reply to a report to ask about it, such as "Why did that one fail?". In Slack, mention the bot in the report's thread.

## Changes

You can ask for a change in chat as you do in Ask Marmot. The people who may approve it do so [in a direct message](approvals-in-chat.md) or in Marmot. A channel never approves a change.

An agent you ask for in chat is drafted there. You look the draft over and save it in Marmot.

## Limitations

- The bot reads text. It can't open pictures, files or voice messages.
- Marmot takes the password out of a connection you paste before your model reads it. Anything else you write goes to your model, a password or key on its own included. When a message looks like it holds one, Marmot answers it and warns you. Delete the message in chat, change the credential and add the connection in Marmot.
- Messages in chat are also kept by the chat service, under its own rules.
- One chat account can send 20 messages a minute, and one channel 60.

## Next steps

- [Connect Slack](slack.md)
- [Connect Discord](discord.md)
- [Connect Telegram](telegram.md)
- [Approve changes in chat](approvals-in-chat.md)
