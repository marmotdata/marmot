The Metabase plugin catalogues dashboards, questions, metrics and models, and links them to the warehouse tables they read. Dashboards CONTAIN their cards; a table FEEDS each card that reads it and every dashboard showing that card; a model or question FEEDS the cards built on it.

Query builder cards name their tables directly. Native SQL cards are scanned for the tables after `FROM` and `JOIN` (ignoring optional clauses, CTEs, subqueries and comments) and matched against the tables Metabase has synced. Tables are named the way the warehouse's own Marmot plugin names them, so edges land on the assets that plugin creates; this plugin creates no table assets, and edges to tables not yet catalogued are dropped.

Assets are named after their collection path, for example `marketing/finance/overview`. Set `zone` when you catalogue more than one Metabase.

## Signing in

Create an API key under **Settings > Authentication > API keys** (Metabase 0.49 and later) in a group with read access to the collections and databases to discover. On older servers, set `username` and `password` instead.

Tested against Metabase 0.63. Older query and dashboard formats, including those from before 0.48, are read too.
