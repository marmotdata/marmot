---
title: Assets
description: Read an asset's page, describe it with notes, documentation, tags, owners, links and glossary terms, and add assets that no plugin catalogs.
---

import { ThemedImg } from '@site/src/components/ThemedImg';

# Assets

An asset is one thing in the catalog, such as a table, topic, dashboard, model or spreadsheet. Most assets come from [pipelines](Populating/Pipelines.md), which keep them up to date, and you add context on top: notes, documentation, owners, tags, links and [glossary terms](glossary.md). Find an asset with [search](queries.md) or on **Discover** and open it to see its page:

<ThemedImg
  lightSrc="/img/asset-page-light.png"
  darkSrc="/img/asset-page-dark.png"
  alt="The page of the dbt model fct_gmv_daily, with its owners, tags and links, the Metadata, Documentation, Schema and Lineage tabs, and the About this asset panel with its description, the glossary term GMV and its nearest lineage"
  size="window"
/>

The panel at the side, **About this asset**, holds the description, the glossary terms under **What it means** and the nearest assets upstream and downstream under **Where it flows**.

## Read an asset page

An asset shows only the tabs that apply to it:

| Tab | Shows | Appears for |
| --- | --- | --- |
| **Metadata** | The properties its plugins recorded, and under **Identity** its MRN and every plugin and person that has written to it | Every asset |
| **Documentation** | Pages written about the asset, with sub-pages and images | Every asset |
| **Schema** | Columns and their types, descriptions and glossary terms | Assets with a schema |
| **Lineage** | The graph of what feeds it and what it feeds, down to columns where known; see [lineage](lineage.md) | Every asset |
| **Run history** | Each run of the job the asset stands for, with outcome and duration | Jobs and DAGs that report runs |
| **Queries** | Queries run through Marmot against the table in the last 14 days | Tables, for people with `assets:query` |
| **Query** | The SQL that defines it | Views and models that record one |
| **Environments** | Its metadata in each environment, such as staging and production | Assets cataloged in more than one environment |
| **Contents** | The files and folders it holds | Drives and folders |

**Query table** opens the table in [Query](query-data.md) with a starter query written in the source's dialect. It appears on tables for people who can query data.

### Links to other systems

These links are part of [what Marmot works out by itself](what-marmot-works-out.md).

Some pages open with what the asset is linked to in other systems, such as the Kubernetes Service that serves a Grafana data source. Marmot makes such a link by itself when one asset names an address and exactly one other asset answers to it. It also links a dashboard or alert rule to the Kubernetes namespace or workload its queries name exactly. Each link says what shows it and when that was last read. When two assets answer to the same address, Marmot links neither. The same goes for two things that share an [MRN](MRNs/index.md), such as the Services of two clusters without a name.

A name such as `loki.monitoring.svc` means something only inside its own cluster. Marmot follows it when it can tell which cluster the source runs in. It can when the pipeline reached the source by its Service name, such as `grafana.monitoring.svc`. An IP address alone doesn't tell, as other networks use the same ones. When Marmot can't tell, people with `ingestion:manage` see a question on the asset's page and choose the cluster once for the whole pipeline. The question says which pipeline read each cluster, or who sent it when Marmot didn't read it itself. A cluster needs a name of its own when another has things of the same name, so the page first asks for the **Cluster name** of those that lack one. The page then says who chose it and when, and they can take it back there. They can also change a cluster that Marmot found itself.

You see a link only when you may view both assets. [Lineage](lineage.md) follows links too, so the graph of a Kubernetes Service goes on to the dashboards behind it. A link starts no agent or notification.

## Describe an asset

Anyone with `assets:manage` can add to what the catalog says about an asset, alongside what its plugins record:

- **Owners**: select **Add owner** and find a person or team. Owners are who people ask about the asset, and they hear about changes to it through [notifications](Notifications/index.md).
- **Tags**: select **Add tag**. Tags from plugins and [asset rules](asset-rules.md) are shown too; [search](queries.md) finds assets by tag with `@tag: "finance"`.
- **Links**: select **Add link** and give a name and URL, such as the runbook or the dashboard built on the asset.
- **Glossary terms**: select the plus beside **What it means** and find a term. Terms on single columns are set on the **Schema** tab.
- **Notes**: open the menu beside the asset's name and select **Edit notes**. Notes are a short line on what the asset is and who uses it, shown with the description its plugin sent. Both are shown as Markdown.
- **Documentation**: on the **Documentation** tab select **Write the first page**. A good first page says what one row means, how the asset is built and who to ask. Add sub-pages for anything longer, and images where a diagram says it better.

### Say that a table is replaced

When a new table takes over from an old one, open the old one, select **Add replacement** and choose the new one. The old table's page then says what replaces it, who said so and when. Ask Marmot, agents and AI tools connected over [MCP](MCP/index.md) are told the same, unless they can't view the new table. People without an account aren't told.

One person's word is shown as not confirmed yet. An owner of the old table confirms it with **Confirm**, or a second person with `assets:manage` where the table has no owner. An owner who says it confirms it at the same time. From then on searches and lists of tables to query put the new table before the old one, and models are told to use it and to say why. The owners are notified when somebody else says that their table is replaced.

**Undo** takes it back at once. It also stops applying while either table is gone from the catalog, and it follows both when they are renamed.

To hear about changes to an asset you don't own, follow it with the bell beside its name. See [notifications](Notifications/index.md#owned-and-followed-assets).

## Add an asset manually

Add an asset yourself when no plugin can reach it, such as a spreadsheet a team keeps or a system you can't connect Marmot to. A manual asset isn't refreshed, so its owners keep it up to date. When a plugin exists for the place you name, the form links to it, and a pipeline is the better choice.

1. On **Discover**, select **New asset** (`assets:manage`).
2. Enter a **Name**, such as `seller_fee_overrides`. Letters, numbers, dots, dashes and underscores are allowed.
3. Choose a **Type** such as **Spreadsheet**, or type your own.
4. Under **Where it lives**, choose or type the system, such as **Google Sheets**.
5. Check **Owners**. You're added by default; add the team who keeps it.
6. Optional: write a **Description** in Markdown and add **Tags**, **Glossary terms**, **Links** or **Metadata**. **Metadata** takes several `key: value` lines pasted at once.
7. Select **Create asset**.

The form for a spreadsheet Finance keeps:

<ThemedImg
  lightSrc="/img/new-asset-light.png"
  darkSrc="/img/new-asset-dark.png"
  alt="New asset filled in with the name seller_fee_overrides, type Spreadsheet, Google Sheets under Where it lives, Admin User as owner and a description of the fee rates it holds"
  size="panel"
/>

An asset's name, type and place together must be unique. If they match an existing asset, the form says so and links to it.

To declare assets in code instead, use [Terraform](Populating/Terraform.md) or the [API](Populating/API.md).

## Delete an asset

Open the menu beside the asset's name and select **Delete asset**. The asset leaves the catalog with its documentation, owners, tags and lineage. The source isn't touched, so the next run of a pipeline that catalogs it adds it again, as a new asset without that context. To keep it out, exclude it in the pipeline's filters first.

## Troubleshooting

| What you see | What to do |
| --- | --- |
| No **Add owner**, **Add tag** or **New asset** | Your role lacks `assets:manage`. Ask an admin; see [users, roles and access](Configure/access-control.md). |
| No **Queries** tab or **Query table** on a table | Your role lacks `assets:query`, or no source that answers queries reaches the table. See [query your data](query-data.md). |
| An asset you deleted is back | A pipeline still catalogs it. Exclude it in that pipeline's filters. |

## Next steps

- [Glossary](glossary.md): define the terms you link to assets and columns.
- [Asset rules](asset-rules.md): add links and glossary terms to every asset that matches a query.
- [Data products](data-products.md): group assets that are used together.
