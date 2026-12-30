The BookStack plugin catalogues a BookStack wiki through its REST API: its shelves, books, chapters and pages, with each page's Markdown, or its HTML converted to Markdown, as documentation. A shelf contains its books, a book its chapters and the pages outside any chapter, and a chapter its pages. A page that links to another catalogued page, by its `/link/<id>` permalink or its address, draws a `REFERENCES` edge to it. Marmot gets tools to search, read, update and create pages in the books you list, and a trigger that starts a task when a page in a watched book is saved.

## Before you start

Create an API token under **Edit Profile**, **API Tokens**, for a user whose role has the **Access system API** permission. Discovery needs view permission on the content you want catalogued. Tools that update or create pages need edit and create permission on those books, and undoing a created page needs delete permission. BookStack shows drafts only to the person who wrote them, so the drafts option catalogues the token user's own drafts.

Tools work only in the books listed under **Books** in the pipeline's **Tools** settings (`tools.books`), by slug, which is empty unless you set it.

## Content only some may see

Everyone who can view assets in Marmot sees what the plugin catalogues, so a shelf, book, chapter or page that only some of the wiki's people may see is left out. A chapter or page takes the limits of the book or chapter it is in, unless it has permissions of its own that let everyone in. Something limited later leaves the catalog with the next run, and what people wrote on it in Marmot is put away and comes back with it. The run's log says how many were left out. Once something is left out, chapters and pages past `max_pages` leave the catalog too. Tools and the trigger leave out the same: they answer for a limited page as if it weren't there.

BookStack tells every token which items have permissions of their own, and an item without any, in a book and chapter without any, is catalogued. Two role permissions of the token's user say more:

| Role permission | Tells |
| --- | --- |
| **Manage all book, chapter & page permissions** | Whom an item with permissions of its own is for |
| **Manage roles & role permissions** | Which roles see content by default, so whether one more role let in means that others are left out. In a wiki where most people see nothing by default, give the token this one, or every item without permissions of its own is catalogued |

Neither is required. Where the plugin can't tell who may see a page, the page is catalogued and its text stored, but search and assistants don't read that text, and `text_closed_reason` in the page's metadata says what opens it. The run's log says how many there are. The tools and the trigger work with such a page.

A draft that the drafts option brings in stays closed in the same way, since only its author sees it.

BookStack has no read-only form of these permissions. To open every text without them, use an account that sees only what everyone may and turn on `include_limited`. It catalogues everything the account sees and doesn't ask who else may.

A role that may view all pages by default counts as everyone, so a page such a role may not see is left out. A role that sees nothing by default counts only when it holds more people than all the roles that may see the item: then the item is left out. So a role that you made for Marmot doesn't open a wiki whose other roles see nothing by default. If every role but Admin is like that, only what lets everyone in is catalogued. Visitors who are not signed in don't count.

Search and assistants read a page's text only when every role with people in it may see the page. An asset with a closed text gets no description made from it.

All this takes one more request for every 100 items with permissions of their own, one for each such item and one for each role.

## Naming

Every asset's name starts with the wiki's host as `url` gives it, so two wikis never share an asset. Shelves, books, chapters and pages are named by their BookStack IDs, which stay the same when they are renamed or moved, for example `mrn://asset/page/bookstack/"wiki.example.com".42`. Absolute links between pages resolve when they point at the address in `url` or at the address BookStack reports as its own.

## What is read

Discovery never reads page revisions, comments, the audit log or users. Of a role it keeps only which content it may view. A page answer from the API also carries its comments; the plugin discards them unread. People appear only as display names, as an item's owner, creator and last editor, and email addresses are never read. A book that comes back empty loses the pages Marmot had of it, since a token that may no longer see them looks the same as pages somebody deleted. A run stops after `max_pages` pages and keeps up to 128 KiB of each page's text.

The trigger passes a page's name to the task only as untrusted detail. Every write names the task run, chat turn or MCP call behind it in the page's revision changelog, a created page ends with a footer naming the same, and deleting a created page needs the receipt the creation returned, so it works only on pages the tools made. Deleted pages go to BookStack's recycle bin.
