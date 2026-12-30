The Trello plugin catalogues the structure of your Trello account: each workspace and the boards in it. Every custom field of a board becomes a column of its schema, with its type and, for a dropdown field, its options. A board's open lists, in board order, and its label names are kept as metadata. Each workspace contains its boards. Trello's API exposes no link between boards, so no lineage is drawn between them.

Discovery asks Trello for structure only and never reads a card, a comment, an attachment, a checklist or an email address. Private boards are left out, and closed boards are skipped unless you include them. Something limited later leaves the catalog with the next run. What people wrote on it in Marmot is put away and comes back with it. Board members appear by display name only, and only when you opt in. The card preview is off until you turn it on. When it is on, it shows the name, list, labels, due date and custom field values of ten open cards, and never a card's description or members. A board made private since the last run has no preview.

Search and assistants read the descriptions only of public workspaces and boards, and of boards open to the whole enterprise. A description that only a workspace's members may see is kept as documentation, which people still see in Marmot, and `text_closed_reason` says what opens it. If your account sees only what everyone may, turn on `include_limited` to open them all. Naming a workspace in `workspaces` only narrows what is read.

## Before you start

Trello issues an API key per Power-Up. Create a Power-Up in the [Power-Up admin portal](https://trello.com/power-ups/admin) under a workspace you administer, then open its **API key** tab and generate a key. On the same page, follow the link to generate a token, and approve it as the Trello user whose boards you want to catalog. The token reads what its user can see, so use an account that is a member of every board you want in Marmot.

Discovery, the preview and the triggers need only the `read` scope. The tools that create, archive, move and comment on cards need `read,write`. The scope is the `scope` parameter in the address of the token link, so set it to `read` before you approve a token for a pipeline without tools. Tools change only the boards listed under `tools.boards`, which is empty unless you set it. A card or list on a private board that isn't listed is answered for as if it weren't there. The archive and restore tools act only on cards the create tool made, proven by the receipt it returned.

A workspace is named by its ID or by its short name, the part of its URL after `/w/`. A board ID is the 24-character `id` in the board's JSON export, which you get by adding `.json` to the board's URL.

## Limits

Trello allows 100 requests every 10 seconds for each token. Discovery makes three requests per board, four with members, and when Trello says a window is used up, the plugin waits for the next one before carrying on. Any failed read fails the whole run, so a denied read never wipes metadata or reads as a removal.

Only boards that belong to a workspace are catalogued. A board keeps at most 200 list names and 50 label names, a dropdown field at most 50 options and a board at most 100 member names.
