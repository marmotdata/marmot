---
title: Get Tasks in Discord or Slack
description: Post approvals, failed runs and results from Tasks to a team's Discord or Slack channel, and get approval requests as direct messages.
---

import { TipBox } from '@site/src/components/Steps';

# Get Tasks in Discord or Slack

Marmot can post a team's Tasks events to a Discord or Slack channel: changes waiting for [approval](approve-changes.md), failed runs and [results](results.md). People who link their chat account also get the approval requests they can act on as direct messages. Marmot connects out to Discord and Slack, and neither connects into your instance.

A chat button never approves anything. **Claim** tells the channel you'll review a change, and the link opens it in Marmot. Approving happens there, with a recent sign-in for the riskiest changes and another person when the change needs one.

## Before you start

- A Slack workspace or Discord server is connected under **Settings → Connections**. See [connections](../connections.md); an admin does this once.
- Marmot's bot has been added to the channels it should post in.
- You own the team, or hold `team:manage`.

## Add a channel for a team

1. Open **Settings → Teams**, select the team and open its **Integrations** tab.
2. Under **Chat channels**, select **Add channel**.
3. Choose the **Workspace** and the **Channel**.
4. Under **Post**, choose what to send: **Approvals needed**, **Failed runs** or **Results**.
5. Optional: turn on **Include the start of each result**.
6. Select **Add channel**.

<TipBox variant="warning" title="Results can carry data">
**Include the start of each result** posts part of what the task found, which can include data it read. Everyone in the channel sees it, whether or not they could see it in Marmot.
</TipBox>

Select **Send test** on the channel to check that Marmot can post there. **Turn off** pauses a channel and **Remove channel** stops it; messages already posted stay.

A channel posts as the person who last saved it. If that person can no longer see Tasks, the channel stops posting until someone who can saves it again.

## Get approvals as direct messages

Link your Discord or Slack account to get a direct message for each change you can approve:

1. Open **Account → Notifications**.
2. Under **Chat accounts**, select **Link Slack** or **Link Discord** and sign in.

To link with a code instead, select **Link with a code instead** and copy the code. In Slack, send `/marmot link` followed by the code. In Discord, type `/marmot link`, choose the command and paste the code. The code expires after 10 minutes.

Once linked, **Claim** buttons count as you. **Unlink** stops direct messages and Claim buttons counting as you.

The Tasks pages also offer this when a chat workspace is connected: **Get approvals in Slack** with **Message me** or **Pick a channel**.

## Troubleshooting

| What you see | What to do |
| --- | --- |
| **No chat workspace connected** | Ask an admin to connect Discord or Slack under **Settings → Connections**. |
| "Could not list channels. Check the bot is in the workspace." | Add Marmot's bot to the workspace or server, then try again. |
| "The test message was not delivered." | Invite the bot to the channel. Private Slack channels need an invitation. |
| A channel stopped posting | The person who saved it lost access to Tasks. Open the channel and save it again. |
| No direct messages | Link your chat account under **Account → Notifications**. You only get changes you can approve. |

## Next steps

- [Approve changes](approve-changes.md): what happens after you claim a change.
- [Read results](results.md): where a posted result links to.
- [Webhooks](../../Notifications/webhooks.md): send a team's catalog notifications to any web address.
