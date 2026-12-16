---
title: Get started as a data owner
description: Find the assets you own in Marmot, describe them with notes, documentation, owners, tags and glossary terms, follow the ones you depend on and watch the pipelines that keep them current.
---

import { Steps, Step } from '@site/src/components/Steps';
import { ThemedImg } from '@site/src/components/ThemedImg';

# Get started as a data owner

Help people find and understand the assets you own: give them owners, a description, documentation, tags and glossary terms, and hear when something changes. Pipelines catalog the assets; you add the context they can't know. Each step links the page with the details.

## Before you start

- Your sources are in the catalog. If not, ask an admin to [connect them](for-admins.md).
- Your role has `assets:manage`, which describing assets needs. The built-in `user` role is read-only, so ask an admin for a role with it; see [users, roles and access](../Configure/access-control.md).

<Steps>
  <Step title="Find your assets">

On **Discover**, search for a table or topic by name, or narrow the results with the filters, such as **Provider** or **Tags**. Once assets have owners, the **Owner** filter narrows them to a person or team. The [query language](../queries.md) finds a set precisely, such as `@type: "table" AND @tag: "finance"`.

  </Step>
  <Step title="Add owners and tags">

Open an asset, such as `orders`. Select **Add owner** and pick yourself or your team, then select **Add tag** for the words people search by. Owners are who people ask about the asset, and they hear about changes to it:

<ThemedImg
  lightSrc="/img/guide-asset-page-light.png"
  darkSrc="/img/guide-asset-page-dark.png"
  alt="The orders table's page, with Add owner, the commerce and finance tags beside Add tag, Add link, the bell beside the name and the About this asset panel with What it means and Where it flows"
  size="window"
/>

  </Step>
  <Step title="Describe it">

Open the menu beside the asset's name and select **Edit notes** for a short line on what it is and who uses it. On the **Documentation** tab, select **Write the first page**: say what one row means, how the asset is built and who to ask. Add a runbook or dashboard with **Add link**. See [describe an asset](../assets.md#describe-an-asset).

  </Step>
  <Step title="Link glossary terms">

Select the plus beside **What it means** and find a term, such as GMV, so people and agents know what the asset holds. Terms on single columns are set on the **Schema** tab. If the term doesn't exist yet, create it in the [glossary](../glossary.md). To link a term to every asset that matches a query, use an [asset rule](../asset-rules.md).

  </Step>
  <Step title="Follow what you depend on">

You hear about assets your teams own without doing anything. To hear about an asset you don't own, such as an upstream table, select the bell beside its name and choose the changes to hear about. See [notifications](../Notifications/index.md).

  </Step>
  <Step title="Watch the pipelines">

On **Plugins**, each pipeline's row shows its last run and a square for each recent run, red where one failed. Open a pipeline and select a run to see why it failed and what it changed; see [pipeline runs](../Populating/runs.md).

  </Step>
</Steps>

Your asset now shows its owners, tags and notes on **Discover**, and anyone who opens it sees the documentation and glossary terms you added.

## Next steps

- [Assets](../assets.md): every tab on an asset's page and adding assets no plugin catalogs.
- [Data products](../data-products.md): group the assets you own that are used together.
- [Get started as a data user](for-data-users.md): what the people using your data see.
