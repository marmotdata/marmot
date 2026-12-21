The Smartsheet plugin catalogues the structure of your Smartsheet workspaces: each workspace, the folders in it and the sheets, reports and dashboards they hold. A sheet's columns become its schema, with each column's type, the options of a drop-down, the primary column, the system column type and whether a formula fills it. A workspace contains its folders and items, and a folder its nested folders and items. The sheets a report reads, and the sheets a sheet's cross-sheet references read, draw `DEPENDS_ON` edges to the report or sheet. A dashboard draws a `REFERENCES` edge to each sheet and report its widgets show or link to.

Discovery asks Smartsheet for structure only and never reads a row, a cell, an attachment, a discussion or a contact. A column formula's text is never kept, because it can hold names and addresses. Owners and sharing are not catalogued, because Smartsheet gives a sheet's owner only as an email address. The row preview is off until you turn it on. When it is on, it shows ten rows and never asks for contact, multi-contact, created-by or modified-by columns.

## Before you start

The Smartsheet API is available on Business and Enterprise plans. Generate an access token in Smartsheet under **Account**, then **Apps and integrations**, then **API access**, and set it as `token`. The token reads what its user can see, so use an account that is shared on the workspaces you want to catalog. Set `region` to `eu` or `au` when your account is on smartsheet.eu or smartsheet.au. Workspace and sheet IDs are shown under **Properties** in each item's menu.

To connect instead, the Marmot instance needs a Smartsheet app, which you register in Smartsheet's Developer Tools with Marmot's redirect URL. The connection asks for the `READ_SHEETS` and `READ_SIGHTS` scopes, and `WRITE_SHEETS` when tools are used. Marmot exchanges the connection for an access token before every run. Without an app, a connected pipeline fails with a message saying so, and you set a token instead.

Tools change only the sheets listed under `tools.sheets`, which is empty unless you set it. The delete tool deletes only rows the add tool made, proven by a receipt tied to the token. Tools never write contact, formula, system, multi-select or predecessor columns, or a cell that holds a formula.

## Limits

Smartsheet limits each token to about 300 requests a minute. When a request is refused for the limit, the plugin waits as Smartsheet asks, doubling the wait each time up to a minute, and sends it again. Any failed read fails the whole run, so a denied read never wipes metadata or reads as a removal.

Discovery makes two requests per sheet and one per report and dashboard, so a large account spends part of a run waiting for the limit. Only items in workspaces are catalogued: sheets in a person's own Sheets folder are not. Lineage is drawn only between items the same run catalogues; a source outside the run stays in the item's metadata. Cell links between individual cells are not read, since Smartsheet shows them only inside rows.
