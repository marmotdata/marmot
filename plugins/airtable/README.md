The Airtable plugin catalogues the schema of your Airtable bases: each base, its tables with every field as a column, and each table's views. A column keeps the field's type and description, the choices of a select field, the table a linked-record field points to, the field a lookup or rollup reads and the text of a formula, with field IDs written as field names. Each base contains its tables and each table its views. A linked-record field draws a `REFERENCES` edge to the table it links to, and a lookup or rollup field draws a `DEPENDS_ON` edge from the table it reads, with column lineage from the source field to the lookup or rollup. Marmot keeps one edge between two tables in each direction, so where a lookup or rollup and a linked-record field join the same pair, the `DEPENDS_ON` edge is the one kept.

Discovery reads the metadata API only and never reads a record, so no cell values, collaborators or attachments reach the catalog, and there are no row counts. The record preview is off until you turn it on; when it is on, people in collaborator fields show by name and attachments by file name, never by email address or URL.

## Before you start

Create a personal access token in the Airtable builder hub under **Personal access tokens**, with the `schema.bases:read` scope and access to the bases you want to catalog, or to a whole workspace. Everyone who can view assets in Marmot sees what the plugin catalogues. Add `schema.bases:write` for the tools that change table and field descriptions, and `data.records:read` only if you turn on the record preview.

To connect instead, the Marmot instance needs an Airtable OAuth integration registered under **OAuth integrations** in the builder hub, with the same scopes and Marmot's redirect URL. Airtable requires PKCE for every OAuth integration and needs no review for one. Marmot exchanges the connection for an OAuth access token before every run. Without an integration, a connected pipeline fails with a message saying so, and you set a token instead.

A base ID is the part of the base's URL that starts with `app`.

## Who may see the texts

Airtable's metadata API does not say who may see a base. The plugin catalogues every base the token can see, with the long descriptions of its tables, so search and assistants do not read those texts, and the asset's `text_closed_reason` says what opens them. People still see them in Marmot. An asset with a closed text gets no description made from it. Use an account that sees only what everyone may, then turn on `include_limited`.

## Limits

Airtable allows five requests a second per base. The plugin spaces its requests to stay under that and, when Airtable still answers that the limit was reached, waits as Airtable asks before trying again, up to a minute. Discovery costs one request per base plus one per page of the base list. Any failed read fails the whole run, so a denied read never wipes metadata or reads as a removal. A base named in the settings that the token cannot see fails the run too.

Synced tables are marked as synced, but Airtable's metadata API does not say which base or table they come from, so they get no lineage to their source. Workspaces are not catalogued, since the metadata API does not expose them outside Enterprise plans. A select field keeps at most 50 choices.
