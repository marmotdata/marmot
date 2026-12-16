---
title: Ask Marmot
description: Ask questions about your catalog and data in plain language, and have Marmot make changes for you once you approve them.
---

import { ThemedImg } from '@site/src/components/ThemedImg';

# Ask Marmot

Ask Marmot is an assistant on every page of a Marmot Cloud instance. Ask it about your catalog and your data, or ask it to do something, such as tag an asset or write its documentation. It acts only as you: every lookup and every change goes through Marmot's API with your own sign-in, so it can see and do exactly what you can. Every change waits for you to approve it.

For work that should happen without you, such as a nightly check, use [Tasks](Tasks/index.md) instead. Ask Marmot only runs while you're there.

## Ask a question

Open Ask Marmot in any of these ways:

- Select **Ask Marmot** in the top bar.
- Press Ctrl+J, or ⌘J on a Mac.
- Type a question into the box on **Home**.
- Type a question into the search palette (Ctrl+K) and choose to ask it.

Ask Marmot starts with the page you're on, shown as **Using this page** under the message box, so "who owns this?" on an asset's page means that asset. Select **Don't use this page** to ask without it.

While it works, Ask Marmot lists what it looked up, such as "Searched the catalog 3 times" or "Traced lineage". Expand the list to see each step, and follow the links in the answer to check it on the asset's own page.

## What it can look at

Ask Marmot reads what you can read: assets and their schemas, lineage, owners, tags, the glossary, knowledge entries, data products, pipeline runs, Tasks and their results, and the Marmot docs. When you can query data (`assets:query`) and a source answers queries, it can also run read-only SQL. A query result shows its rows and the SQL that ran, with **Copy SQL** and **Open in Query** to carry on in [Query](../query-data.md). Every query it runs appears in [query audit](../query-audit.md) under your name.

## Approve a change

When you ask for a change, Ask Marmot proposes it and waits:

1. Read the proposed change. **Details** shows the exact request it will send.
2. Select **Apply** to make it, or **Decline**.
3. Optional: select **Undo** on a change you applied, for changes that can be reversed.

It can change what you can change, such as descriptions, tags, glossary terms, column annotations, documentation pages, knowledge entries, data products, lineage edges and saved queries, and it can run, pause and resume tasks. A proposed change you don't decide expires after 15 minutes. A change that removes something asks you to confirm it's you first.

## Conversations

**Past conversations** lists your earlier conversations, and **New conversation** starts a fresh one. You can delete a conversation, or all of them with **Clear all**. Nobody else sees your conversations.

Conversations are kept for 30 days after their last message. Someone with `assistant:manage` can change this between 1 and 365 days under **Settings → Ask Marmot**:

<ThemedImg
  lightSrc="/img/cloud-settings-assistant-light.png"
  darkSrc="/img/cloud-settings-assistant-dark.png"
  alt="Settings, Ask Marmot, with conversations kept for 30 days, and Suggest questions and tasks turned on under Suggestions"
  size="panel"
/>

The same page turns **Suggest questions and tasks** on or off. Suggestions are questions on **Home** and ready-made tasks picked for your instance's catalog. **Refresh suggestions** picks them again after the catalog changes.

## Who can use it

Using Ask Marmot needs `assistant:use`, which the `admin` and `user` roles hold. To turn it off for some people, give them a custom role without it; see [access control](access-control.md).

Ask Marmot answers only when you're signed in to Marmot in your browser. API keys, service accounts and connected apps can't use it. Agents use the [MCP server](../MCP/index.md) instead.

## Limitations

- Answers can be wrong. Check anything that matters against the asset, run or query it links to.
- Each instance has a daily and monthly allowance for Ask Marmot. When it runs out, Ask Marmot says so until the allowance renews.
- A request that needs too many steps stops part way. Ask a narrower question, such as one asset or one pipeline at a time.

## Troubleshooting

| What you see | What to do |
| --- | --- |
| No **Ask Marmot** in the top bar | Your role lacks `assistant:use`. Ask an admin. |
| "Marmot only works from your own sign-in." | You're using an API key or a connected app. Sign in to Marmot in your browser. |
| "Marmot has reached this instance's limit for now." | The instance's allowance has run out. Try again later. |
| "That took too many steps, so Marmot stopped." | Ask about fewer things at once. |
| "That change was already decided or has expired." | The proposal timed out after 15 minutes. Ask again. |
| Ask Marmot can't find something you know exists | You may not have access to it. Check with the asset's owner or an admin. |

## Next steps

- [Tasks](Tasks/index.md): run work like this on a schedule or when an alert fires.
- [Query your data](../query-data.md): what a source needs before anyone can query it.
- [Access control](access-control.md): roles and the permissions Ask Marmot uses.
