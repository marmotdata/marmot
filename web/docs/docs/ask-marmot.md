---
title: Ask Marmot
description: How Marmot's built-in assistant answers questions about your catalog and data, makes changes you approve, and what it sends to the language model.
---

import { ThemedImg } from '@site/src/components/ThemedImg';

# Ask Marmot

Ask Marmot is the assistant built into Marmot. Ask it about your catalog and your data, or ask it to do something, such as tag an asset or write its documentation. It has your permissions and nothing more. Every change to the catalog waits for your approval, and a change to another system follows [its own approval rules](approve-changes.md). It answers with a language model your administrator connects: Marmot connects out to the model's API, and the model never connects to Marmot.

To turn it on, see [Set up Ask Marmot](Configure/ask-marmot.md). On the hosted product, see [Ask Marmot on Marmot Cloud](Cloud/ask-marmot.md) for what differs.

## How it works

1. You write a message. Marmot sends it to the model as you wrote it, with instructions and a list of the lookups the model may ask for.
2. The model asks for lookups. Marmot runs each one through its own API as you, and sends the result back.
3. When the model asks for a change, Marmot shows it to you and waits. The model can't approve it.
4. The model writes an answer from what it read. Marmot shows the answer with the results and links behind it.

Each answer runs only for your own request, using your browser's sign-in or your [linked chat account](Chat/index.md#link-your-account). API keys, service accounts and connected apps can't use Ask Marmot. Agents use the [MCP server](MCP/index.md) instead.

## Where to ask

- Select **Ask Marmot** in the top bar, or press Ctrl+J (⌘J on a Mac).
- Type a question into the box on **Home**, or pick a suggested question.
- Type a question into the search palette (Ctrl+K) and choose **Ask Marmot**.
- Send a message in [Slack, Discord or Telegram](Chat/index.md), when an administrator has connected one.

Ask Marmot starts with the page you're on, shown as **Using this page** above the message box, so "who owns this?" on an asset's page means that asset. Select **Don't use this page** to leave it out.

## What it can answer

| Ask about | Example |
| --- | --- |
| Assets, owners, tags, glossary terms, data products and teams | "Find tables about customers and tell me who owns them" |
| Lineage | "Which dashboards use orders?" |
| Knowledge entries | "What is our policy on customer exports?" |
| Pipelines and their runs | "Did any pipelines fail this week?" |
| Your own work | "What needs my attention today?" |
| The data itself | "How many orders did each country place?" |
| Systems with [tools switched on](plugin-tools.md) | "Why did the orders_daily run fail?" |
| [What Marmot worked out by itself](what-marmot-works-out.md) | "What have you learned so far?" |
| Marmot | "How do I connect my data warehouse?" |

Answers about Marmot come from a copy of these docs that ships with the server.

Questions about the data need `assets:query` and a source that [answers queries](data-queries.md).

While it works, Ask Marmot lists each lookup, such as "Searched the catalog". Afterwards they fold into one line you can expand. **Stop** ends an answer and keeps what was written so far. Reloading the page stops it too.

## Query cards

When Ask Marmot runs a query, a card under the answer shows the result as a single figure, a chart or the first five rows. The card also holds what you need to check the answer:

- **SQL** shows the statement that ran.
- **Show table** shows the first rows behind a chart.
- **Open in Query** opens the statement in [Query](query-data.md), where you can change it and run it again.
- A line under the result says what the query covers, such as "Covers only rows where status is not cancelled." It comes from the statement and not from the model. It's missing when Marmot can't read the statement with certainty.

Queries that the answer doesn't rest on fold into one line under the cards, such as **3 earlier queries**. Select it to see the SQL of each.

To keep an answer with its results at an address of its own, select **Make a page** under it. See [Pages](pages.md).

The card for "How many orders did each country place?", with its SQL open:

<ThemedImg
  lightSrc="/img/ask-marmot-query-card-light.png"
  darkSrc="/img/ask-marmot-query-card-dark.png"
  alt="A query card with a bar chart of 1,880 orders by country, the Show table and Open in Query buttons and the SQL statement that ran"
  size="dialog"
/>

A statement that isn't a single read is refused before it reaches the source. Every query that reaches it is recorded in the [query audit](query-audit.md) under your name, with Ask Marmot as the client.

Marmot compares the figures in an answer with what it read: query results, assets, docs pages and your own words, plus sums, differences, averages and percentages of those. When a figure matches none of them, the model has to write the answer again. If one still doesn't match, a line under the answer names it, such as "Marmot could not trace 1,255 to anything it read, so check it before you use it." The figure can be right all the same, so compare it with the query card. When you asked for a figure, no query worked and nothing else Marmot read gives figures, there is no card to compare with. Marmot then says why it has no figure instead of showing the answer.

The catalog changes only when you approve a card. If an answer says that something in it was changed and you saw no card, it wasn't.

An amount has a currency only when a column, the catalog or your own words name one. Otherwise Marmot removes the sign the model added.

### Checks on the query

A query can run without error and still answer a different question. Marmot compares each statement with your question, the columns in the catalog and the values it has seen, and tells the model when one of these looks wrong:

| Check | Example |
| --- | --- |
| A period that takes in too much or too little | `<= '2026-09-01'` for August also takes in 1 September |
| A value the column doesn't hold | `'no-show'` where the column holds `no_show` |
| Rows with no value that a condition drops | `refunded = false` leaves out rows where `refunded` is empty |
| Something in your question that the statement has no condition for | "without the returned ones" when nothing filters on returns |
| Ids where a name exists | `branch_id` when the branches have names |

The model can run the query again before you see an answer. Marmot asks at most twice for one message, and then shows the answer with its query card. It says nothing about a statement it can't read with confidence, so silence doesn't mean the query is right. Check the line under the result, or the SQL, before you rely on a figure.

## Changes

Ask Marmot can propose these changes:

- Edit an asset's description, owners, tags, glossary terms and column annotations.
- Write, edit, move and delete documentation pages.
- Create, edit and delete glossary terms, data products and saved queries.
- Write a [knowledge](knowledge.md) entry, such as what a thread decided, edit one, mark it reviewed or change its status. The card shows the whole text of a new entry, which starts as a draft you own.
- Add lineage between two assets, and remove lineage that was added manually.
- Create a team without members, or edit a team's name and description.
- Change your own preferences, such as the theme and language.

It can also draft an [agent](create-an-agent.md) that works on its own, and answer questions about your agents and what they found. Say what should happen and when, all in one message:

```text
Every Monday at 08:00, tell me how many orders were cancelled last week
```

A message that asks for something on a schedule, when something happens or at the press of a button gets a draft on a card. Nothing is saved until you select **Save**. **Save and run** also starts a first run. It is offered when the agent waits for no event, asks before every change and posts to no channel. If you wanted an answer once, say so and Marmot answers instead. In a language other than English, ask for an agent by name.

It can't change who has access, API keys, sign-in, pipelines, plugins, asset rules or model connections. For those, it offers a button to the page where you can do it.

It can also ask for changes to the systems you catalog, when an administrator has switched on [plugin tools](plugin-tools.md) for the pipeline. Those cards work differently: they keep waiting under **Changes**, someone else may have to approve them and an undo needs approval too. [Approving changes](approve-changes.md) explains the rules. The rest of this section is about changes to the catalog.

### Approve or decline

Each change appears as its own card, with the values before and after. **Details** shows the exact request. Nothing changes until you select the card's button, which names the change, such as **Add tag** or **Update**. Marmot then sends that request as you.

A new tag on the refunds table, waiting for a decision with **Details** open:

<ThemedImg
  lightSrc="/img/ask-marmot-change-light.png"
  darkSrc="/img/ask-marmot-change-dark.png"
  alt="A change card titled Tag refunds as finance, with the exact request under Details and the Add tag and Decline buttons"
  size="dialog"
/>

A card appears only for a change your roles allow. For any other, Ask Marmot tells you that you don't have permission.

**Decline** leaves everything as it is. A change also closes when you write another message instead of deciding, or after 15 minutes. Ask again if you still want it.

A change that removes something needs a sign-in from the last hour. If yours is older, Marmot asks you to confirm it's you first.

### Undo

**Undo** appears on a change that one request can reverse, and works once, for an hour after the change. It covers:

- adding or removing a tag, or one glossary term on an asset;
- removing an asset from a data product;
- writing an asset's description, even where it had none;
- replacing text that was already there on an asset, glossary term, data product, documentation page, team or saved query;
- changing a preference you had already set.

Undo puts the old value back only while what the change wrote is still there. If someone has edited it since, the card says "This has been changed since, so it wasn't undone." and their edit stays. Ask Marmot hears about an undo with your next message.

Other changes, such as creating or deleting something, editing a knowledge entry or annotating a column, have no undo, so check those cards before you approve them.

## What is sent to the model

Each message sends the model:

- your message and the conversation so far, including any change you undid;
- your name, username and browser language, and the date;
- the page you're on, unless you leave it out: its address and title and, in **Query**, the source and the SQL in the editor;
- in Slack, the thread you mention Marmot in, and in Discord and Telegram the message you reply to: names, times and text, but no files;
- the results of lookups, which can include rows from your data when it runs a query and what plugin tools read, such as log lines.

With a model on your own network, all of this stays there. With a hosted API, it goes to that provider under your agreement with them, except for data Marmot recognises as personal or confidential. That goes only to models your administrator [lets have it](Configure/models.md#choose-where-sensitive-data-may-go), and Marmot says so when it stops for that reason. Marmot goes by tags, glossary terms and well-known names, so it misses data that nothing marks.

Your sign-in is never sent. Marmot also looks for credentials, such as private keys, access tokens and passwords in URLs:

| Where it finds one | What happens |
| --- | --- |
| In your message | The message is sent and saved as you wrote it, and a line under it warns you. If the credential is real, change it. |
| In a chat thread | The whole message is left out, and Marmot is told that one was. |
| In a lookup's result or the page you're on | The credential is replaced with `[redacted]` or `[redacted credential]` before the model sees it. |

This check recognises common formats and can miss a credential in another form. It doesn't look for personal data in a message or a row. To keep every row away from the model, whatever it holds, leave `assets:query` out of people's roles.

## Conversations and privacy

Marmot shows a conversation only to the person who had it. Administrators have no page or API that shows other people's conversations. Conversations are stored in Marmot's database, so anyone with direct access to the database can read them.

When you mention Marmot in a Slack thread, it reads that thread and nothing else in the channel. If you mention it there again, it reads only what was written since. The words of the others in the thread, including people without a Marmot account, are kept with your conversation, which nobody else can open in Marmot, and they're deleted with it. Deleting a message in Slack after Marmot has read it doesn't remove it from your conversation, so delete the conversation too. What others wrote counts as something to read, never as a request or an approval.

A conversation keeps your messages, the answers, the results on query cards and what the assistant looked up for them. Long conversations keep only the outline of older lookups. Some providers, such as DeepSeek and Mistral, are to be sent the model's own reasoning again. A conversation with one of their models keeps it, and only for them. By default, a conversation is deleted 30 days after its last message, and an administrator can [change that](Configure/ask-marmot.md#choose-how-long-conversations-are-kept). **Past conversations** lists yours. You can delete one there, or all of them with **Clear all**.

Marmot keeps a separate record of what the assistant did for each person: the lookups it made and the changes that were asked for, approved or declined. This record holds no messages or answers, and it stays in the database after the conversation is deleted.

## Which model answers

Ask Marmot uses the [default model for chat](Configure/models.md#choose-the-defaults). The panel shows its name, and the caption under each answer says which model wrote it.

The model is chosen for every message, so a new default applies to conversations already under way. The new model is sent the earlier conversation too, including what Marmot looked up. That matters when you move from a local model to a hosted one. The conversation then shows a line that names the connection it continues on. To keep an earlier conversation from the new model, start a new one.

Some models can't read a conversation as another model kept it. They start from the most recent messages you can see, and look things up again as they need them. The line in the conversation says so.

The model decides how good the answers are. Small models that run on one machine make more mistakes: they pick the wrong table, miss a filter or stop before they have looked everywhere. Use the largest model you can run, and check answers against the query shown.

## Limitations

- Answers can be wrong. Check anything that matters against the asset, run or query it came from.
- One answer makes at most 20 lookups and changes, and takes at most 5 minutes. For a large request, ask about one asset or pipeline at a time.
- A model can run out of room before it finishes an answer. Marmot asks it once for a shorter one, then tells you. Ask for less at a time, such as fewer rows or one table.
- A message holds up to 8,000 characters.
- You can send 10 messages in a burst, then about 6 a minute.
- It works only while you're there. For something that runs on a schedule or when something happens, ask it to draft an [agent](create-an-agent.md).
- It reads Marmot, the sources Marmot can query, the systems with plugin tools switched on and the Marmot docs. It can't search the web.

## Next steps

- [Set up Ask Marmot](Configure/ask-marmot.md): connect a model and choose who can use it.
- [Change your systems from Ask Marmot](plugin-tools.md): switch on a plugin's tools.
- [Query your data](query-data.md): let a source answer queries.
- [MCP server](MCP/index.md): give your own agents the same catalog.
