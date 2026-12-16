---
title: Get started as a data user
description: Search Marmot for the data you need, read an asset's page and lineage, look up glossary terms, follow assets and ask an AI client about the catalog.
---

import { Steps, Step } from '@site/src/components/Steps';
import { ThemedImg } from '@site/src/components/ThemedImg';

# Get started as a data user

Find the right table, topic or dashboard for a question, check what it means and where it comes from, and know who to ask. Everything here works with the built-in `user` role, which can read the whole catalog. Each step links the page with the details.

## Before you start

- You can sign in to Marmot. If you can't, ask an admin to [invite you](for-admins.md).

<Steps>
  <Step title="Search the catalog">

Type in **Search everything** in the top bar from any page, or open **Discover** for the full list with filters for **Kind**, **Type**, **Provider** and **Tags**:

<ThemedImg
  lightSrc="/img/guide-discover-light.png"
  darkSrc="/img/guide-discover-dark.png"
  alt="Discover with 45 results, filters for kind, type and provider, and assets such as the dim_buyer model and the listings, orders and buyers tables"
  size="window"
/>

Free text such as `orders` finds most things. To narrow a search, select **Build query**, or type a query such as `@type: "table" AND @tag: "finance"`; see [search and the query language](../queries.md).

  </Step>
  <Step title="Read an asset's page">

Open a result, such as `orders`. The page shows its owners and tags, and **About this asset** at the side holds the description, its glossary terms under **What it means** and its nearest assets under **Where it flows**. The **Schema** tab lists columns and **Documentation** holds pages its owners wrote. See [read an asset page](../assets.md#read-an-asset-page).

  </Step>
  <Step title="Trace its lineage">

Select the **Lineage** tab, or **Open lineage** from **Where it flows**, to see what feeds the asset and what's built from it, upstream on the left and downstream on the right. Check it before you rely on a table, and before you change one. See [lineage](../lineage.md).

  </Step>
  <Step title="Look up what a term means">

Open **Glossary** in the sidebar for your organisation's definitions, such as GMV or Active buyer, and the assets linked to each. Terms also appear on **Discover** under the **Glossary terms** filter. See [glossary](../glossary.md).

  </Step>
  <Step title="Follow an asset">

To hear when an asset you use changes, select the bell beside its name and choose the changes to hear about. The bell in the top bar collects your notifications; see [notifications](../Notifications/index.md).

  </Step>
  <Step title="Ask an AI client">

Add Marmot to Claude, Cursor, VS Code or Codex and ask in plain words, such as "what tables do we have about orders?". The client answers from the catalog with your permissions and links each asset to its page. See [connect an AI client](../MCP/connect-a-client.md).

  </Step>
</Steps>

You now know which asset answers your question, what it means, where its data comes from and who owns it.

## Next steps

- [Query your data](../query-data.md): run read-only SQL against a source through Marmot, if your role can.
- [Data products](../data-products.md): find the assets a team publishes for others to use.
- [Knowledge](../knowledge.md): read the policies, decisions and runbooks your company has written down.
