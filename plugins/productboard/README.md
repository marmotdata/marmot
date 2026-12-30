The Productboard plugin catalogues a Productboard workspace through its REST API v2: products, the components nested under them, and the features and subfeatures under those, plus objectives with their key results and release groups with their releases. A product contains its components, a component its nested components and features, and a feature its subfeatures; an objective contains its key results and a release group its releases. A feature draws a `REFERENCES` edge to each release and objective it is linked to, and to each Jira issue connected to it. Descriptions are converted from HTML to Markdown and attached as documentation, up to 128 KiB each.

Discovery reads entities only. It never reads notes, which hold customer feedback, nor companies, users or members, and it never asks for an entity's owner: without the `members_pii:read` scope Productboard redacts owner emails anyway, and the plugin does not request that scope. Email addresses in descriptions are removed, and custom field values are not read; only the names of the custom fields the workspace defines are kept on each product.

## Before you start

A workspace admin creates a public API access token in Productboard under **Settings**, then **Integrations**, and you set it as `token`. The token reads everything in the workspace, so the plugin's own limits are what keep discovery to entities. Everyone who can view assets in Marmot sees what the plugin catalogues, so if only some may see one, list the others in `products`. Objectives are catalogued either way, unless you turn them off.

To connect instead, the Marmot instance needs an OAuth2 application registered at `https://app.productboard.com/oauth2/applications` with Marmot's redirect URL. Discovery needs the `entities:read` scope; tools also need `entities:write` and `entities:delete`. Only a maker with admin access can authorize the application for a workspace. Marmot exchanges the connection for an access token before every run. Without an application, a connected pipeline fails with a message saying so, and you set a token instead.

Tools change only features under the products listed in `tools.products` and the components listed in `tools.components`, including nested components; both are empty unless you set them. The delete tool deletes only features the create tool made, proven by a receipt tied to the token, and the status tool sets only statuses the workspace already has.

## Who may see the texts

Productboard's API does not say who may see a product or feature, so search and assistants do not read those texts, and the asset's `text_closed_reason` says what opens them. People still see them in Marmot. An asset with a closed text gets no description made from it. If everyone may see all that is catalogued, turn on `include_limited`.

## Naming

Set `jira_site` to the host of the Atlassian site your Productboard Jira integration connects to, and `jira_zone` to the zone of the Atlassian pipeline that catalogs it, and each feature points at its connected issues under the name the Atlassian plugin gives them: the site host, the project key and the issue key. Reading Jira connections needs a token allowed to read Productboard's Jira integrations; with `jira_site` empty the plugin does not read them.

## Limits

Productboard allows 50 requests a second per token. When a request is refused for the limit, the plugin waits as `Retry-After` asks, up to a minute, and sends it again. Any failed read fails the whole run, so a denied read never wipes metadata or reads as a removal.

Archived entities, and everything under an archived product or component, are left out unless you include archived ones. Productboard shows the links of other plugin integrations, such as Linear, only to the application that created them, so the plugin draws no lineage to Linear issues. Initiatives, competitors and feature dependencies are not catalogued.
