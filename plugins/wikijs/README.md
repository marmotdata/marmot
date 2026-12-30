The Wiki.js plugin catalogues a Wiki.js wiki through its GraphQL API. It reads the wiki itself, the folders its page paths make and its pages, with each page's text as documentation. Markdown pages keep their text as written, and pages from the visual or code editor are converted from HTML to Markdown. The wiki contains its top-level folders and pages, and each folder its subfolders and the pages directly in it, so the catalog follows the wiki's page tree. A page that links to another catalogued page draws a `REFERENCES` edge to it.

Unpublished and private pages are left out unless you turn them on, and so are pages only some may see. People appear only as display names, as a page's last editor and creator; email addresses are never read. The plugin never reads page history, comments or users. Of groups it reads their size and page rules, never who is in them.

## Supported versions

Wiki.js 2.x. Wiki.js 3 has a different API and is not supported.

## Before you start

Turn on API access under **Administration > API Access**, then create an API key there. For least access, give the key a group of its own with these permissions on the paths you catalogue: `read:pages`, `read:source`, `write:pages` and `manage:pages`. Wiki.js returns a page's text, editor and author names only to a group that may write and manage pages, so discovery needs these even though it changes nothing. A full-access key also works, and lets the plugin read the wiki's title; with any other key the wiki is named by its host.

Tools read only pages under **Paths to read** in the pipeline's **Tools** settings (`tools.paths`), and update or create pages only under **Paths to change** (`tools.write_paths`); both are empty unless you set them. Creating a page needs `write:pages`, and deleting a created page through its undo needs `delete:pages`.

## Content only some may see

Everyone who can view assets in Marmot sees what the plugin catalogues, so a page that only some of the wiki's people may see is left out, and a line in the run says how many were. Something limited later leaves the catalog with the next run, and what people wrote on it in Marmot is put away and comes back with it. The tools and the trigger leave out the same: they answer for a limited page as if it weren't there.

Wiki.js keeps who may see a page in the page rules of its groups, which the plugin reads at the start of a run. A page is catalogued when one of these holds:

- Guests may read it.
- Every group with a rule that lets it read the whole wiki may read it, and the groups that may read it hold more than half of the wiki's people. Administrators and groups with nobody in them don't count.
- Only administrators have accounts.

Someone in two groups counts twice, so where everyone is in one group and teams have groups of their own, the half may not show. Such a page is catalogued as long as the groups that may read the whole wiki hold no fewer people than any group that may not read the page.

That decides what is catalogued. Search and assistants read a page's text only when the wiki's guests may read the page, as Wiki.js has no other group for everybody; for any other page `text_closed_reason` says what opens it.

A page rule with a pattern the plugin can't read counts as not letting the group in.

This takes one more request in a run, and one for every 25 groups. A tool call and each poll of the trigger take the same.

Wiki.js shows its groups only to a key that may change them, with `write:groups` or `manage:groups`. Any other key goes on working: every page it may read is catalogued and its text stored, but search and assistants don't read the texts, and `text_closed_reason` in each page's metadata says why. The tools and the trigger work with those pages. To open the texts without giving the key more rights, use one that sees only what everyone may and turn on `include_limited`. It catalogues every page the key sees, apart from unpublished and private ones.

Unpublished and private pages that you turn on stay closed to search and assistants too, unless `include_limited` is on.

## Naming

Every asset's name starts with the wiki's host as `url` gives it, so two wikis never share an asset. A page is named by its Wiki.js page ID, which stays the same when the page moves, for example `mrn://asset/page/wikijs/"wiki.example.com".42`. A folder is named by its locale and path, for example `mrn://asset/folder/wikijs/"wiki.example.com".en.engineering.runbooks`.

## Limits

Any failed read fails the whole run, so a refused read never withdraws what the catalog holds. A run stops after `max_pages` pages and keeps up to 128 KiB of each page's text. Wiki.js counts a page as changed when a page it links to is created or deleted, so its last change time can move without an edit. An update through a tool keeps the page's tags, publishing and scripts, and refuses a page whose text is over 64 KiB, since its undo could not restore it.
