---
title: Lineage
description: How Marmot records which assets feed which, down to columns, where the edges come from and how to send your own.
---

import { ThemedImg } from '@site/src/components/ThemedImg';

# Lineage

Lineage shows which assets feed which: the topic that loads a table, the models built from it and the dashboards at the end. Marmot draws it on every asset's **Lineage** tab, and where it knows how columns map, down to the column.

## Read the graph

Open an asset and select its **Lineage** tab, or **Open lineage** from **Where it flows**:

<ThemedImg
  lightSrc="/img/lineage-graph-light.png"
  darkSrc="/img/lineage-graph-dark.png"
  alt="The lineage graph for the gmv_daily view: two Kafka topics feed the orders and listings tables, which feed gmv_daily"
/>

- Upstream assets are on the left and downstream on the right.
- **Depth** sets how many steps out the graph reaches. An asset with more beyond the depth shows a handle such as "+3 upstream".
- **Observed** adds edges Marmot saw happen, from an agent's recorded runs or its data queries, to the ones declared for it. **Structure** adds containment, such as the database a table sits in.
- A partitioned table is one asset on the graph, with the links of all its partitions. Its **Contents** tab lists the partitions.
- Selecting an asset opens its details beside the graph, with its owners and how it connects to the asset you started from.

Declared edges are solid and observed edges dashed; **Legend** explains the rest.

## Trace columns

An edge that carries column-level lineage shows how many columns it maps. Select the edge to trace them: both assets list their mapped columns, a line joins each source column to the column it feeds and the rest of the graph fades. Hover a column to see how it's derived.

<ThemedImg
  lightSrc="/img/lineage-columns-light.png"
  darkSrc="/img/lineage-columns-dark.png"
  alt="The orders to gmv_daily edge traced to columns: placed_at feeds day, amount_gbp feeds gmv_gbp and fee_gbp feeds fees_gbp"
/>

**Hide columns**, Escape or selecting the background ends the trace.

## Where lineage comes from

- **Plugins.** Plugins that see how data moves record it as they catalog. dbt records models from their refs, Airflow records DAGs from the datasets they produce and consume, and PostgreSQL records views from their definitions, down to the column. See each plugin's page in the [plugin directory](Plugins/index.md).
- **The API.** Send edges, with or without column mappings, from your own pipelines. This is the recommended way for new integrations.
- **OpenLineage.** Tools that already emit [OpenLineage](open-lineage.md) events can send them to Marmot as they are.
- **Manually.** With permission to manage assets, select an asset on the graph and choose **Add upstream** or **Add downstream**. Select an edge and press Delete to remove one.
- **Agent runs.** When an agent records a run, such as through the [Claude Agent SDK](Agents/claude-agent.md) or [LangChain](Agents/langchain.md) integrations, Marmot records an observed edge from each asset it looked up to the agent. The key needs `assets:manage` as well as `agents:emit` for these edges.
- **Links to other systems.** Marmot adds an edge when one asset names an address that exactly one other answers to; see [links to other systems](assets.md#links-to-other-systems). Nobody can delete these. They go when the source no longer names the address.
- **Data queries.** When an agent's service account [queries](data-queries.md) a table, Marmot records an observed edge from the table to the agent.

## Send lineage from your own pipelines

`POST /api/v1/lineage/batch` records a list of edges between assets by [MRN](MRNs/index.md). Both assets of an edge must already be in the catalog. `column_lineage` is optional; each entry names the target column and the source columns it's derived from:

```bash
curl -X POST https://marmot.example.com/api/v1/lineage/batch \
  -H "X-API-Key: <api-key>" \
  -H "Content-Type: application/json" \
  -d '[{
    "source": "mrn://asset/table/postgresql/analytics.public.orders",
    "target": "mrn://asset/model/dbt/analytics.marts.fct_orders",
    "type": "DIRECT",
    "column_lineage": [
      { "from_columns": ["order_id"], "to_column": "order_id" },
      { "from_columns": ["amount_gbp", "fee_gbp"],
        "to_column": "net_gbp", "transform": "expression" }
    ]
  }]'
```

MRNs in the older form without a kind, such as `mrn://table/postgresql/orders`, are accepted too. Sending an edge that already exists refreshes its column lineage, so a pipeline can send its lineage on every run. An edge of another `type` between the same two assets is an edge of its own, and a pipeline that stops sending one leaves the other. The graph draws a single line for them, the one that data moves along if there is one. Two assets can have up to 20 edges of types that Marmot doesn't know, and any number of the ones it does, such as `FEEDS`, `DEPENDS_ON` and `REFERENCES`. An edge beyond that is left out, and the answer or the run says so. `POST /api/v1/lineage/direct` records a single edge without column lineage. The [API reference](api-reference.md) has the full schema.

## Next steps

- [What Marmot works out by itself](what-marmot-works-out.md): the links and joins beside the lineage a source declares.
- [OpenLineage](open-lineage.md): send lineage from tools that emit OpenLineage events.
- [Create a community plugin](Develop/create-community-plugin.md): record lineage from a plugin of your own.
- [Data queries](data-queries.md): query a table you found through its lineage.
