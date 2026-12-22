The Wiki.js plugin catalogues a Wiki.js wiki through its GraphQL API. It reads the wiki itself, the folders its page paths make and its pages, with each page's text as documentation. Markdown pages keep their text as written, and pages from the visual or code editor are converted from HTML to Markdown. The wiki contains its top-level folders and pages, and each folder its subfolders and the pages directly in it, so the catalog follows the wiki's page tree. A page that links to another catalogued page draws a `REFERENCES` edge to it.

Unpublished and private pages are left out unless you turn them on. People appear only as display names, as a page's last editor and creator; email addresses are never read. The plugin never reads page history, comments, users or groups.

## Supported versions

Wiki.js 2.x. Wiki.js 3 has a different API and is not supported.

## Before you start

Turn on API access under **Administration > API Access**, then create an API key there. For least access, give the key a group of its own with these permissions on the paths you catalogue: `read:pages`, `read:source`, `write:pages` and `manage:pages`. Wiki.js returns a page's text, editor and author names only to a group that may write and manage pages, so discovery needs these even though it changes nothing. A full-access key also works, and lets the plugin read the wiki's title; with any other key the wiki is named by its host.

Tools read only pages under **Paths to read** in the pipeline's **Tools** settings (`tools.paths`), and update or create pages only under **Paths to change** (`tools.write_paths`); both are empty unless you set them. Creating a page needs `write:pages`, and deleting a created page through its undo needs `delete:pages`.

## Naming

Every asset's name starts with the wiki's host as `url` gives it, so two wikis never share an asset. A page is named by its Wiki.js page ID, which stays the same when the page moves, for example `mrn://asset/page/wikijs/"wiki.example.com".42`. A folder is named by its locale and path, for example `mrn://asset/folder/wikijs/"wiki.example.com".en.engineering.runbooks`.

## Limits

Any failed read fails the whole run, so a refused read never withdraws what the catalog holds. A run stops after `max_pages` pages and keeps up to 128 KiB of each page's text. Wiki.js counts a page as changed when a page it links to is created or deleted, so its last change time can move without an edit. An update through a tool keeps the page's tags, publishing and scripts, and refuses a page whose text is over 64 KiB, since its undo could not restore it.
