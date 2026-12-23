---
title: Insights
description: See how people and agents use your catalog and your data on the Insights page.
---

import { ThemedImg } from '@site/src/components/ThemedImg';

# Insights

The **Insights** page shows how people and agents use your catalog and your data. It has two views, **Catalog** and **Data queries**, and the time range applies to the whole page: the last 24 hours, 7 days or 30 days. The view and range are kept in the page's address, so a link you share opens the same dashboard.

## Catalog view

Choose **Catalog** for how the catalog itself is used and how complete it is:

<ThemedImg
  lightSrc="/img/metrics-ui-light.png"
  darkSrc="/img/metrics-ui-dark.png"
  alt="The Insights page on its Catalog view, with asset views, searches, stale assets and owned assets, then the most viewed assets, top searches, top owners, asset types and top data providers"
/>

It shows:

- **Asset views** and **Searches**, with their trend over the range.
- **Stale assets**: assets whose pipeline is behind its usual schedule, with when each was last refreshed.
- **Owned**: the share of assets with an owner. Assets without one are the ones nobody can answer questions about.
- The most viewed assets, top searches, top owners, asset types and top data providers.
- **Searches that found nothing**: each entry is something people looked for and the catalog couldn't answer. It's the list most worth acting on, by adding the asset, a [glossary term](glossary.md) or a tag people search for.

If you cannot see the catalog view, ask an administrator for access to it.

## Data queries view

Choose **Data queries** for the read-only queries people and agents run through Marmot with [query your data](query-data.md). It shows how many queries ran, how many were refused by policy before running and how many failed at the source, then the top callers, the busiest sources, the most queried tables and recent activity.

The view appears for people who can query data (`assets:query`) or read the query log (`access:view`), and opens by default for them. With `access:view`, **Open query audit** goes to the full log of each query; see [query audit](query-audit.md).

Queries run directly against a warehouse, outside Marmot, aren't counted.

## Next steps

- [Query audit](query-audit.md): every query run through Marmot, who ran it and why one was refused.
- [Monitoring and metrics](metrics.md): scrape Marmot's Prometheus metrics for your own monitoring.
- [Users, roles and access](Configure/access-control.md): grant `metrics:view` and `access:view`.
