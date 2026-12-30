The Notion plugin catalogues the pages and databases of a Notion workspace, so the wiki page that explains a dashboard, or the database a team tracks its datasets in, is findable next to the data it describes. Each page's content becomes its documentation, and the person who created a page or database is its owner.

Pages are linked to the page or database holding them, and a database to the page it sits on, so the catalog keeps Notion's tree. A page inside a column or toggle is linked to the page holding that block. The pages inside a database (its rows) are left out by default, since in a task tracker they are tasks, not documents. Trashed pages are always left out. Notion's API calls a database's table a *data source*, and a database with several data sources is catalogued as one database asset per data source.

## Before you start

The plugin sees exactly what the integration has been given: in Notion, a page or database is shared with an integration from its **Connections** menu, and everything under it comes along. **Connect to Notion** asks you to choose the pages to share, and the plugin never sees the refresh token or the app's secret.

Without a connection, create an [internal integration](https://developers.notion.com/docs/create-a-notion-integration) with the **Read content** capability, share the pages to catalogue with it, and use its secret. Give it **Read user information without email addresses** too to record owners by name; with email addresses, a person without a name is named by their email. Without the user capability the plugin still runs and leaves owners out. Leave *Update* and *Insert content* off.

## Content only some may see

Everyone who can view assets in Marmot sees what the plugin catalogues. Notion's API doesn't say which people may see a page, so the plugin looks at the token instead. An internal integration and **Connect to Notion** read only the pages someone chose for them: share only pages that everyone may see, with what is under them, as a page below that fewer people may see can come along. A page you stop sharing leaves the catalog with the next run, and what people wrote on it in Marmot is put away and comes back with it.

A personal access token reads everything its owner may see, private pages included. A run with one catalogues all of it and stores its text, but search and assistants don't read the texts, and `text_closed_reason` in each page's metadata says why. If everyone may see what that person sees, turn on `include_limited` to open them. The check is one request in each run.

## Limits

Notion allows about three requests a second on most plans (ten on Business and Enterprise), and each page's content is one request, so a workspace of 2,000 pages takes around ten minutes. A rate-limited or overloaded request (429 or 529) is retried after Notion's `Retry-After`, up to a minute. Search is Notion's own and may stop early on a large workspace, which the run logs. Page content is kept up to 128 KiB per page.
