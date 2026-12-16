---
title: Roll out Marmot to your team
description: Start Marmot with one team, give its most used assets owners, documentation and a small glossary, see what people look for with Insights, then add the next team.
---

import { Steps, Step } from '@site/src/components/Steps';
import { ThemedImg } from '@site/src/components/ThemedImg';

# Roll out Marmot to your team

Start with one team's sources, make those assets answer the questions people ask, then add the next team. The steps are the same on open source Marmot and on [Marmot Cloud](Cloud/set-up.md).

## Before you start

- Marmot is running and you can sign in as an administrator. See [Run it yourself](quick-start.md) or [Get started](Cloud/getting-started.md) on Marmot Cloud.
- You've chosen one team that uses data every day, such as Analytics Engineering.

## How it works

People trust a catalog when the first things they search for have an owner, a description and a definition. One team's area covered well beats everything covered thinly, and [Insights](insights.md) shows what to fix next.

<Steps>
<Step title="Catalog the team's sources">

Create a pipeline for each source the team uses, such as its warehouse, its dbt project and its dashboards, and run it on a schedule. Leave other teams' sources for later, so search results stay on this team's data. See [Pipelines](Populating/Pipelines.md), or [Pipelines on Marmot Cloud](Cloud/pipelines.md).

</Step>
<Step title="Give the most used assets owners">

Ask the team which tables, models and dashboards they use most, or check **Most viewed assets** on **Insights** once they've started. On each one, select **Add owner** and add the team or person to ask. Owners also hear about changes to their assets. If the team doesn't exist yet, create it under **Settings → Teams**. See [Assets](assets.md#describe-an-asset).

</Step>
<Step title="Document those assets">

For each of those assets, write a short description and a first page on the **Documentation** tab: what one row means, how it's built and who to ask. Add the team's runbooks and metric definitions as [knowledge](knowledge.md) entries linked to their assets, so people and agents find them from the asset.

</Step>
<Step title="Start a small glossary">

Define the few terms the team argues about, such as GMV or Active buyer, and link each to the assets and columns that hold it. To link a term to every asset that matches a search, use an [asset rule](asset-rules.md). See [Glossary](glossary.md).

</Step>
<Step title="Invite the team">

Under **Settings → Members**, select **Add member** and choose **Invite by email**, or let the team sign in through single sign-on. Add each person to their team so they see the assets they own. See [Users, roles and access](Configure/access-control.md#members), or [Set up Marmot Cloud](Cloud/set-up.md) for Cloud.

</Step>
<Step title="Check usage on Insights">

Open the **Catalog** view of **Insights** with **Last 30 days**. **Asset views** and **Searches** show whether the team uses the catalog, and **Owned** shows the share of assets with an owner:

<ThemedImg
  lightSrc="/img/rollout-insights-kpis-light.png"
  darkSrc="/img/rollout-insights-kpis-dark.png"
  alt="The Insights Catalog view's summary: asset views and searches with their trends, 3 stale assets behind their usual schedule and 90.9% of assets owned"
  size="panel"
/>

Make sure each asset in **Most viewed assets** has an owner and documentation.

</Step>
<Step title="Fill the gaps people search for">

**Searches that found nothing** lists what people looked for and didn't find. Each entry is a missing asset, a missing [glossary term](glossary.md) or a word the catalog doesn't use yet, which a tag or a term fixes:

<ThemedImg
  lightSrc="/img/rollout-searches-nothing-light.png"
  darkSrc="/img/rollout-searches-nothing-dark.png"
  alt="Searches that found nothing on Insights, listing churn, refund rate, customer segments, nps and ltv model with how often each was searched"
  size="panel"
/>

Ask the team what they meant by the top few, then add the source, the term or the tag.

</Step>
<Step title="Add the next team">

Once the team's searches find what they need and its most viewed assets are owned and documented, repeat from the first step with the next team. The first team's owners answer questions about their assets. As more teams depend on the same assets, group them into [data products](data-products.md).

</Step>
</Steps>

## Check that it worked

On **Insights**, over the last 30 days, the team keeps searching, **Owned** rises and **Searches that found nothing** gets shorter. If searches drop off, ask the team what they couldn't find.

## Troubleshooting

| What you see | What to do |
| --- | --- |
| **Insights** isn't in the sidebar, or shows no access | Ask an administrator for the permission it needs. See [Insights](insights.md). |
| **Owned** stays low | Owners are set per asset. Start with **Most viewed assets** and work down. |
| A search finds an asset people don't recognise | Its name isn't the word people use. Link a [glossary term](glossary.md) or add a tag with that word. |

## Next steps

- [Insights](insights.md): every panel on the page, and the data queries view.
- [Notifications](Notifications/index.md): tell owners about changes to their assets.
- [MCP server](MCP/index.md): connect the team's assistants to the same catalog.
