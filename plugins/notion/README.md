The Notion plugin catalogues the pages and databases of a Notion workspace, so the wiki page that explains a dashboard, or the database a team tracks its datasets in, is findable next to the data it describes. Each page's content becomes its documentation, and the person who created a page or database is its owner.

Pages are linked to the page or database holding them by `CONTAINS` edges, and a database to the page it sits on, so the catalogue keeps Notion's tree. A page inside a column or toggle is linked to the page holding that block. The pages inside a database (its rows) are left out by default, since in a task tracker they are tasks, not documents; turn on `include_database_rows` for a database used as a wiki. Trashed pages are always left out.

Notion's API calls a database's table a *data source*; a database with several data sources is catalogued as one Database asset per data source.

## Signing in

The plugin sees exactly what the integration has been given: in Notion, a page or database is shared with an integration from its **Connections** menu, and everything under it comes along.

On a Marmot with a Notion connection, select **Connect to Notion** and choose the pages to share. Marmot sets `token` before each run; the plugin never sees the refresh token or the app's secret.

Without a connection, create an [internal integration](https://developers.notion.com/docs/create-a-notion-integration), give it the capabilities below, share the pages to catalogue with it, and set `token` to its secret.

| Capability | Needed for |
| --- | --- |
| Read content | Pages, databases and page content |
| Read user information without email addresses | Owners, by name. With email addresses, a person without a name is named by their email |

Without the user capability the plugin still runs and leaves owners out. Leave *Update* and *Insert content* off.

## Limits

Notion allows about three requests a second on most plans (ten on Business and Enterprise), and each page's content is one request, so a workspace of 2,000 pages takes around ten minutes. A rate-limited or overloaded request (429 or 529) is retried after Notion's `Retry-After`, up to a minute. Search is Notion's own and may stop early on a very large workspace, which the run logs. Page content is kept up to 128 KiB per page.
