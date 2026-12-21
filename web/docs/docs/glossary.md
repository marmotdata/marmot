---
sidebar_position: 5
title: Glossary
---

import { ThemedImg } from '@site/src/components/ThemedImg';

# Glossary

The glossary defines your organisation's business terms, such as GMV or Active buyer, so everyone means the same thing by them. Terms link to the assets and columns that hold them, which tells people and agents what a table means.

Open **Glossary** in the sidebar. Terms are listed on the left; each opens with its definition, the assets linked to it and where it sits among other terms:

<ThemedImg
  lightSrc="/img/glossary-light.png"
  darkSrc="/img/glossary-dark.png"
  alt="The glossary with its list of terms and the GMV term open, showing its definition, two linked assets and its related terms"
  size="panel"
/>

## Create a term

Select **Create term** and give it a name and a **Definition**. The definition does the work, so write it as the answer to "what exactly counts as this". "An order exists from the moment payment is authorised; a cart isn't an order" settles arguments; "an order is a purchase" doesn't.

The same form places the term among others:

- **Parent term** nests it under a broader one, which keeps a growing vocabulary navigable: **Order** with *GMV* and *Net revenue* underneath, or **PII** with *Erasure request*. On Marmot Cloud, a role granted on a term also reaches every term nested under it.
- **Related terms** links terms that sit beside each other, such as *GMV* and *Take rate*, without one owning the other.

## Link terms to assets

On a term, select **Link assets**. **Suggested** lists assets whose name, tags or description mention the term, so the obvious matches are quick to add; search to find anything else:

<ThemedImg
  lightSrc="/img/glossary-suggested-light.png"
  darkSrc="/img/glossary-suggested-dark.png"
  alt="Link assets for GMV, with two assets already linked and a suggested Metabase dashboard named Marketplace health"
  size="dialog"
/>

From an asset's page, add a term under **What it means** in the panel beside it:

<ThemedImg
  lightSrc="/img/glossary-on-asset-light.png"
  darkSrc="/img/glossary-on-asset-dark.png"
  alt="The About this asset panel for the buyers table, with Erasure request under What it means"
  size="dialog"
/>

## Link terms to columns

A term can also describe one column. On an asset's **Schema** tab, select a field, then **Glossary terms** to link one; the term then shows beside the column:

<ThemedImg
  lightSrc="/img/glossary-on-column-light.png"
  darkSrc="/img/glossary-on-column-dark.png"
  alt="The Schema tab of dim_buyer, with Erasure request on the consent_state column and Active buyer on lifetime_orders"
  size="panel"
/>

## Link terms automatically

Linking manually doesn't keep up with a growing catalog. An [asset rule](asset-rules.md) links a term to every asset that matches a query and keeps doing it as new assets arrive, so "every table in the revenue mart carries Net revenue" stays true without anyone maintaining it. Terms can also be declared in [Terraform](Populating/Terraform.md) with `marmot_glossary_term`, which suits a vocabulary a governance group reviews.

## Import terms from a pipeline

Plugins such as Glossary file, DataHub and OpenMetadata bring in the glossary a source system curates. Each run updates the terms it sends, and a term that disappears from the source is deleted on the next successful run. A term stays when another pipeline still sends it, or when someone created or edited it in Marmot. The related terms a source records are linked both ways, and a term is linked to the assets the source puts it on when Marmot already holds them. An import only adds these links, so a link removed in the source stays in Marmot until someone removes it. [Assets that disappear from a source](MRNs/index.md#assets-that-disappear-from-a-source) explains the rule, which is the same for assets.

## Find terms

Terms are searchable alongside everything else. The **Glossary terms** filter on **Discover** narrows results to terms, and `@kind: "glossary"` does the same in the [query language](queries.md).

## Next steps

- [Asset rules](asset-rules.md): link terms to matching assets automatically.
- [Data products](data-products.md): group the assets a term describes.
