---
title: Roll out Marmot to your team
description: Start Marmot with one pilot team, give its most used assets owners, documentation and a small glossary, measure what people look for with Insights, then widen to the next team.
---

import { Steps, Step } from '@site/src/components/Steps';
import { ThemedImg } from '@site/src/components/ThemedImg';

# Roll out Marmot to your team

Get a catalog people come back to by starting with one team's sources, making those assets answer the questions people ask, and widening only once that team uses it. It works the same on open source Marmot and on [Marmot Cloud](Cloud/set-up.md), and each step links the page that does it.

## Before you start

- Marmot is running and you can sign in as an administrator. See [Run it yourself](quick-start.md) or [Get started](Cloud/getting-started.md) on Marmot Cloud.
- You've picked a pilot team: one team that uses data every day and has questions about it, such as Analytics Engineering.

## How it works

A catalog earns trust when the first things people search for have an owner, a description and a definition. Covering one team's area well does more than cataloging everything thinly, and [Insights](insights.md) shows you what to fix next.

<Steps>
<Step title="Catalog the pilot team's sources">

Create a pipeline for each source the pilot team works with, such as its warehouse, its dbt project and its dashboards, and run it on a schedule. Leave other teams' sources for later, so the pilot team's search results are about their own data. See [Pipelines](Populating/Pipelines.md), or [Pipelines on Marmot Cloud](Cloud/pipelines.md).

</Step>
<Step title="Give the most used assets owners">

Ask the pilot team which tables, models and dashboards they use most, or check **Most viewed assets** on **Insights** once they've started. On each one, select **Add owner** and add the team or the person people should ask. Owners also hear about changes to their assets. Create the team first under **Settings → Teams** if it doesn't exist. See [Assets](assets.md#describe-an-asset).

</Step>
<Step title="Document those assets">

For the same assets, write a short note on what each one is, and a first page on the **Documentation** tab saying what one row means, how it's built and who to ask. Write down the team's runbooks and metric definitions as [knowledge](knowledge.md) entries linked to the assets they apply to, so people and agents find them from the asset.

</Step>
<Step title="Start a small glossary">

Define the handful of terms the pilot team argues about, such as GMV or Active buyer, and link each to the assets and columns that hold it. A few precise definitions are worth more than a long list. To link a term to every asset that matches a search, use an [asset rule](asset-rules.md). See [Glossary](glossary.md).

</Step>
<Step title="Invite the pilot team">

Under **Settings → Members**, select **Add member** and choose **Invite by email**, or let the team sign in through single sign-on. Add them to their team, so they see the assets they own. See [Users, roles and access](Configure/access-control.md#members), or [Set up Marmot Cloud](Cloud/set-up.md) for Cloud.

</Step>
<Step title="Measure with Insights">

Open **Insights** on its **Catalog** view with **Last 30 days**. **Asset views** and **Searches** show whether the team is using the catalog, and **Owned** shows the share of assets with an owner:

<ThemedImg
  lightSrc="/img/rollout-insights-kpis-light.png"
  darkSrc="/img/rollout-insights-kpis-dark.png"
  alt="The Insights Catalog view's summary: asset views and searches with their trends, 3 stale assets behind their usual schedule and 90.9% of assets owned"
  size="panel"
/>

**Most viewed assets** lists where people spend their time. Check that each of those has an owner and documentation.

</Step>
<Step title="Fill the gaps people search for">

**Searches that found nothing** lists what people looked for and didn't find. Each entry is a missing asset, a missing [glossary term](glossary.md) or a word people use that the catalog doesn't, which a tag or a term can fix:

<ThemedImg
  lightSrc="/img/rollout-searches-nothing-light.png"
  darkSrc="/img/rollout-searches-nothing-dark.png"
  alt="Searches that found nothing on Insights, listing churn, refund rate, customer segments, nps and ltv model with how often each was searched"
  size="panel"
/>

Ask the pilot team what they meant by the top few, then add the source, the term or the tag.

</Step>
<Step title="Widen to the next team">

When the pilot team's searches find what they need and its most viewed assets are owned and documented, pick the next team and repeat from the first step. Ask the pilot team to answer the new team's questions about the assets they own, and group shared assets into [data products](data-products.md) as more teams depend on them.

</Step>
</Steps>

## Check that it worked

On **Insights**, over the last 30 days, the pilot team's searches keep coming back, **Owned** rises as you add owners and **Searches that found nothing** gets shorter. If searches drop off, ask the team what they looked for and couldn't find.

## Troubleshooting

| What you see | What to do |
| --- | --- |
| **Insights** isn't in the sidebar, or shows no access | Ask an administrator for the permission it needs. See [Insights](insights.md). |
| **Owned** stays low | Owners are set per asset. Start with **Most viewed assets**, then work down. |
| A search finds an asset people don't recognise | Its name isn't the word people use. Link a [glossary term](glossary.md) or add a tag with that word. |

## Next steps

- [Insights](insights.md): every panel on the page, and the data queries view.
- [Notifications](Notifications/index.md): let owners hear about changes to their assets.
- [MCP server](MCP/index.md): let the team's assistants read the same catalog.
