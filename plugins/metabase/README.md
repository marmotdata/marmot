The Metabase plugin catalogues dashboards, questions, metrics and models, and links them to the warehouse tables they read. Dashboards contain their cards; a table feeds each card that reads it and every dashboard showing that card; a model or question feeds the cards built on it.

Query builder cards name their tables directly. Native SQL cards are scanned for the tables after `FROM` and `JOIN` (ignoring optional clauses, CTEs, subqueries and comments) and matched against the tables Metabase has synced.

## Supported versions

Tested against Metabase 0.63. Older query and dashboard formats, including those from before 0.48, are read too. API keys need Metabase 0.49 or later; on older servers, sign in with a username and password.

## Required permissions

Create an API key under **Settings > Authentication > API keys** in a group with read access to the collections and databases to discover.

## Naming

Assets are named after their collection path, for example `marketing/finance/overview`. Set a zone when you catalogue more than one Metabase.

Tables are named the way the warehouse's own Marmot plugin names them, so edges land on the assets that plugin creates. This plugin creates no table assets, and edges to tables not yet catalogued are dropped.
