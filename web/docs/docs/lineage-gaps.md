---
title: Fill the gaps in lineage
description: Find where plugins and OpenLineage leave lineage incomplete, then add the missing edges on the lineage graph, with the API or with Terraform.
---

import { ThemedImg } from '@site/src/components/ThemedImg';

# Fill the gaps in lineage

Add the edges that plugins and OpenLineage can't see, so an asset's [lineage](lineage.md) shows everything that feeds it. You can add an edge on the lineage graph, or from code with the direct lineage API or Terraform.

## Before you start

- You can manage assets (`assets:manage`). See [users, roles and access](Configure/access-control.md).
- Both assets of the edge are in the catalog. Add one that no plugin reaches, such as a spreadsheet, with [add an asset manually](assets.md#add-an-asset-manually).
- For the API, you have an API key from **Account → API keys** or a [service account](Configure/access-control.md#service-accounts), in `MARMOT_API_KEY`.

## Find the gaps

Plugins record the lineage they can see inside one system, such as dbt models from their refs or PostgreSQL views from their definitions; each plugin's page in the [plugin directory](Plugins/index.md) says what it records. Tools that emit [OpenLineage](open-lineage.md) events add the jobs they run. What's usually missing is anything between those systems:

- Edges that cross tools, such as a custom consumer that loads a Kafka topic into a table.
- Scripts and notebooks that read one dataset and write another.
- Spreadsheets and exports that people feed in or take out.
- Jobs run manually or on a schedule outside your orchestrator.

To find them, open the **Lineage** tab of an asset people rely on and walk upstream. A table with nothing upstream that you know is loaded from somewhere is a gap.

## Add an edge on the graph

1. Open the asset's **Lineage** tab and select the asset on the graph.
2. Select **Add upstream** for an asset that feeds it, or **Add downstream** for one it feeds.
3. Under **Search the catalog**, type part of the other asset's name.
4. Select the asset. Marmot adds the edge straight away and shows **Lineage added**.

Adding `sellers` as an upstream of `fct_payouts`:

<ThemedImg
  lightSrc="/img/lineage-gaps-add-upstream-light.png"
  darkSrc="/img/lineage-gaps-add-upstream-dark.png"
  alt="Add upstream asset for fct_payouts, with the search sellers and matching assets including the sellers table and the dim_seller model"
  size="dialog"
/>

To remove an edge, hover over it and select its **Delete edge** button, or focus it and press Delete, then confirm with **Delete edge**. An edge a plugin declares comes back on that plugin's next run, so fix those in the plugin's source instead.

## Add edges from code

Use the direct lineage API from scripts and pipelines, so the edge is sent again on every run and stays current. It's the recommended path for new integrations over [OpenLineage](open-lineage.md). Edges name assets by [MRN](MRNs/index.md), which each asset shows under its name.

`POST /api/v1/lineage/batch` records a list of edges in one call. This records that the `sellers` table feeds the `fct_payouts` model:

```bash
curl -X POST https://marmot.example.com/api/v1/lineage/batch \
  -H "X-API-Key: ${MARMOT_API_KEY}" \
  -H "Content-Type: application/json" \
  -d '[{
    "source": "mrn://asset/table/postgresql/sellers",
    "target": "mrn://asset/model/dbt/fct_payouts",
    "type": "DIRECT"
  }]'
```

The answer has one result per edge, in the order sent, with a `status` of `created`, `existing`, `duplicate` (the same edge twice in one request) or `failed` with an `error`. A request with a failed edge still answers `200`, so check each result. Sending an edge that already exists refreshes it, and an edge can carry `column_lineage`; see [send lineage from your own pipelines](lineage.md#send-lineage-from-your-own-pipelines).

`POST /api/v1/lineage/direct` records one edge and returns it with its `id`. `DELETE /api/v1/lineage/direct/<edge-id>` removes it.

To keep edges with the rest of your infrastructure, Terraform's `marmot_lineage` resource declares one edge:

```hcl
resource "marmot_lineage" "sellers_to_fct_payouts" {
  source = "mrn://asset/table/postgresql/sellers"
  target = "mrn://asset/model/dbt/fct_payouts"
}
```

The Go, Python and TypeScript [SDKs](SDK/index.md#write-edges) call the same endpoints.

## Check that it worked

Open the target asset's **Lineage** tab and select the source asset on the graph. Under **How it connects to**, **Recorded** says **Declared** and **Declared by** names who added the edge. That's you for an edge added on the graph, the API key's owner or service account for one sent from code, or the pipeline that records it:

<ThemedImg
  lightSrc="/img/lineage-gaps-declared-by-light.png"
  darkSrc="/img/lineage-gaps-declared-by-dark.png"
  alt="How it connects to fct_payouts: direction Upstream, relationship Feeds, recorded Declared, declared by lineage-sync, observed in 1 run"
  size="panel"
/>

Declared edges are solid on the graph. Observed edges, which Marmot records when an agent looks up or queries an asset, are dashed, and **Observed** shows or hides them; **Legend** explains each style.

## Troubleshooting

| What you see | What to do |
| --- | --- |
| No **Add upstream** or **Add downstream** | Select an asset on the graph first. If they still don't appear, your role lacks `assets:manage`. |
| `Permission denied` from the API | The API key's owner needs a role with `assets:manage`. |
| A batch result says `failed` with `Failed to create lineage edge`, or `/lineage/direct` answers `Failed to create lineage` | Check both MRNs name assets in the catalog, for example with `GET /api/v1/mrn/resolve?mrn=<mrn>`. Add a missing asset first. |
| An edge you deleted is back | A plugin or a script still declares it. Change it at the source. |
| An edge doesn't show **Delete edge** | Edges to agents and the markers for cycles can't be deleted. |

## Next steps

- [Lineage](lineage.md): read the graph and trace columns.
- [Send OpenLineage events](Populating/send-openlineage-events.md): connect tools that already emit OpenLineage.
- [Assign ownership across the catalog](ownership.md): give the assets you've connected an owner.
