The ClickUp plugin catalogues the structure of your ClickUp workspaces: each workspace, its spaces, the folders in each space and the lists in each folder or directly in a space. Spaces, folders and lists keep the statuses their tasks move through, and the custom fields of a list become the columns of its schema, with their type and the options of a drop-down or labels field. A workspace contains its spaces, a space its folders and folderless lists, a folder its nested folders and lists. A relationship field that links one list to another draws a `REFERENCES` edge to the linked list.

Discovery asks ClickUp for structure only and never reads a task, a comment or an attachment. ClickUp sends email addresses with every member; the plugin drops them, and keeps member display names only when you turn members on. The task preview is off until you turn it on. When it is on, it shows the name, status and custom field text of ten tasks, and leaves out people, email, phone, location, attachment and relationship fields.

## Before you start

Create a personal API token in ClickUp under **Settings**, then **Apps**, and set it as `token`. The token reads what its user can see, so use an account that is a member of the spaces you want to catalog. Everyone who can view assets in Marmot sees what the plugin catalogues. A workspace ID is the first number in a ClickUp URL, and a list ID is the number after `/li/`.

To connect instead, the Marmot instance needs a ClickUp OAuth app, which a workspace owner or admin creates under **Settings**, then **Apps**, with Marmot's redirect URL. ClickUp's OAuth has no scopes: the person connecting picks the workspaces the app may reach, and the app can then read and change everything that person can in them. Marmot exchanges the connection for an access token before every run. Without an app, a connected pipeline fails with a message saying so, and you set a token instead.

Tools change only the lists listed under `tools.lists`, which is empty unless you set it. The delete tool deletes only tasks the create tool made, proven by a receipt tied to the token, and the status tool sets only statuses the list already has.

## Content only some may see

A private space is left out with all it holds, unless you name it in `spaces`. So is a private folder with all it holds, and a private list. The run says how many it left out, and what became private since the last run leaves the catalogue. The tools, the triggers and the preview answer for a private list as if it weren't there. Turn on `include_limited` to catalogue all of them and let the tools reach them.

The plugin asks ClickUp once per folder and once per list whether it is private, and waits when the limit per minute is reached. If ClickUp does not tell the token, the folder or list stays in the catalogue and the run logs how many there are, since a private one may be among them. Search and assistants do not read the description of such a list, nor that of a list in a private space you name; its `text_closed_reason` says what opens it. An asset with a closed text gets no description made from it.

## Limits

ClickUp limits requests per token per minute, by workspace plan. When a request is refused for the limit, the plugin waits until the time ClickUp gives in `X-RateLimit-Reset`, up to a minute, and sends it again. Any failed read fails the whole run, so a denied read never wipes metadata or reads as a removal.

Discovery makes two requests per list, one for its custom fields and one for who may see it, so on a plan with a low limit a workspace with thousands of lists spends most of a run waiting for it. Lineage is drawn only between lists the same run catalogues; a link to a list outside the run is kept as the list's `linked_lists` metadata. A field keeps at most 50 options and a list at most 200 custom fields. ClickUp Docs, goals and views are not catalogued.
