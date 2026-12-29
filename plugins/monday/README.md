The monday.com plugin catalogues the structure of your monday.com account: each workspace and the boards in it. Every column of a board becomes a column of its schema, and its groups are kept as metadata. A column keeps its title, type and description. It also keeps the labels of a status or dropdown column and the boards a connect boards or mirror column links to. Each workspace contains its boards. A connect boards column draws a `REFERENCES` edge to the board it links to. A mirror column draws a `DEPENDS_ON` edge from the board it shows, with column lineage from the mirrored columns. Marmot keeps one edge between two boards in each direction. Where a mirror column and a connect boards column join the same pair, the `DEPENDS_ON` edge is the one kept.

Private and shareable boards are left out, since only their subscribers see them. A closed workspace is left out with its boards unless `workspaces` names it. A main board whose workspace monday.com doesn't list, as with the main workspace of some accounts, is cataloged without its workspace if monday.com says that the workspace is open or that it is the main one. If monday.com says neither, the board isn't added, one that Marmot already had stays and the run warns. Something that somebody wrote on in Marmot before it was limited stays, with its last name, description and metadata, until somebody deletes it.

Discovery asks monday.com for structure only and never reads an item, a column value or an update. Board owners appear by display name, never by email address. The item preview is off until you turn it on. When it is on, it shows the name and column text of ten items and leaves out email, phone and location columns. It also leaves out a connect boards or mirror column that shows items of a board discovery leaves out, which takes one more request when the board has such a column. A board made private since the last run has no preview.

## Before you start

Create a personal API token in monday.com from your profile picture under **Developers**, then **My access tokens**. The token reads what its user can see, so use an account that is a member of the boards you want to catalog. A workspace ID is the number in the workspace's URL.

To connect instead, the Marmot instance needs a monday.com app registered in the Developer Center with OAuth enabled, Marmot's redirect URL and the `boards:read`, `workspaces:read` and `users:read` scopes. Marmot exchanges the connection for an OAuth access token before every run. Without an app, a connected pipeline fails with a message saying so, and you set a token instead.

The tools that create, archive and change the status of items need the `boards:write` scope, and the tool that posts an update needs `updates:write`. Tools change only the boards listed under `tools.boards`, which is empty unless you set it. An item on any other board that discovery leaves out is answered for as if it weren't there. The archive tool archives only items the token's own user created, and the status tool sets only labels the column already has.

## Limits

monday.com meters queries by a complexity budget per minute. When a query is refused for the budget or a rate limit, the plugin waits as long as monday.com asks, up to a minute, and sends it again. Any failed read fails the whole run, so a denied read never wipes metadata or reads as a removal.

Lineage is drawn only between boards the same run catalogues; a link to a board outside the run is kept as the board's `connected_boards` or `mirrored_boards` metadata. Boards that hold subitems, documents and dashboards are not catalogued, since the API does not list dashboards. A status or dropdown column keeps at most 50 labels and a board at most 200 group titles.
