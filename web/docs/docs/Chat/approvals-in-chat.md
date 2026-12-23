---
title: Approve changes in chat
description: Approve or decline a change from a direct message in Slack, Discord or Telegram, see which changes need Marmot instead and turn chat approvals off.
---

# Approve changes in chat

Approve a change from the direct message Marmot sends you about it. Whoever may approve a change on its page in Marmot may also approve it there, including the person who asked for it. [Approving changes](../approve-changes.md) says who that is.

## Before you start

- Marmot is connected to [Slack](slack.md), [Discord](discord.md) or [Telegram](telegram.md).
- You have [linked your chat account](index.md#link-your-account).
- An administrator hasn't turned [approvals from chat](#turn-approvals-from-chat-off) off.

## Approve or decline

1. Open the direct message from Marmot. It shows the target, the values the tool is given and what changes.
2. Read the whole plan. If it's too long for chat, open it in Marmot to approve it.
3. Select **Approve**, or **Decline**. If you asked for the change yourself, **Cancel** takes it back.

The message doesn't say what depends on the target, what manages it or whether you can undo the change. Open the change in Marmot to see [the whole card](../approve-changes.md#what-the-card-tells-you) or to [approve it in advance](../approve-changes.md#approve-in-advance).

The message then says what became of the change. When several people may approve it, the first decision settles it and the others' messages say who decided.

You approve the plan the message shows. If the plan has changed since, nothing runs. Each button works once, only for the person it was sent to and only while the change waits.

## Changes you approve in Marmot

For some changes the message has a link to Marmot in place of **Approve**:

| The change | Why |
| --- | --- |
| Needs 2 approvals | Both people approve it in Marmot |
| Can destroy data, removes something from the catalog, can't be undone or recovers by itself, such as a restart | It needs a sign-in from the last hour, which chat doesn't give |
| Asks you to type the name of what it changes | You type it on the change's page |
| Doesn't fit in one message | You read all of it before you approve |

## In a channel

A channel never approves a change, whoever is in it. When you ask for one in a channel and may approve it, Marmot sends you the whole change in a direct message. Once you decide there, the message in the channel shows how it ended and Marmot goes on in the thread. If the direct message can't be sent, the message in the channel links to Marmot.

Where the team's agents post updates, a change that waits appears with these:

- **Claim** tells the others that you are looking at it. It approves nothing.
- **Review in Marmot** opens the change's page.

What the change would do is in the channel only when every member of the channel's team may see it.

## Turn approvals from chat off

Approving from chat is on unless an administrator turns it off. Consider turning it off if a chat account in your company is easier to take over than a Marmot account.

1. Open **Settings → Chat**.
2. Turn off **Let people approve changes from chat**.

Messages about changes then link to Marmot. In the configuration, `chat.approve_from_chat` does the same and can't be changed in Marmot while it is set:

```yaml
chat:
  approve_from_chat: false
```

Every decision is recorded with the change, with the name of whoever made it and the chat service it came from.

## Troubleshooting

| What you see | What to do |
| --- | --- |
| You get no message about a change that waits for you | [Link your account](index.md#link-your-account). The change also waits under **Changes** in Marmot. |
| `That button no longer does anything.` | The change was decided, or its plan changed. Open it in Marmot. |
| `The time to decide this is over.` | Nobody decided in time and nothing changed. Ask for the change again if it is still needed. |
| `You are not one of the people who may decide it any more.` | You left the team that approves it, or lost the access. A Marmot administrator can give it back. |
| `Only the person this was shown to can press that.` | Open the message Marmot sent to you. |
| `Changes are only approved in a direct message.` | Open your direct message from the bot, or the change in Marmot. |

## Next steps

- [Approving changes](../approve-changes.md): what each risk takes, how to undo a change and how to stop everything.
- [What an agent may do](../agent-access.md): choose who approves an agent's changes.
