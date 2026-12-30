The BookStack plugin catalogues a BookStack wiki through its REST API: its shelves, books, chapters and pages, with each page's Markdown, or its HTML converted to Markdown, as documentation. A shelf contains its books, a book its chapters and the pages outside any chapter, and a chapter its pages. A page that links to another catalogued page, by its `/link/<id>` permalink or its address, draws a `REFERENCES` edge to it. Marmot gets tools to search, read, update and create pages in the books you list, and a trigger that starts a task when a page in a watched book is saved.

## Before you start

Create an API token under **Edit Profile**, **API Tokens**, for a user whose role has the **Access system API** permission. Discovery needs only view permission on the content you want catalogued, and sees what that user sees. Everyone who can view assets in Marmot sees what the plugin catalogues, and it does not look at who may see a book, chapter or page, so use an account that sees only what everyone may. Tools that update or create pages need edit and create permission on those books, and undoing a created page needs delete permission. BookStack shows drafts only to the person who wrote them, so the drafts option catalogues the token user's own drafts.

Tools work only in the books listed under **Books** in the pipeline's **Tools** settings (`tools.books`), by slug, which is empty unless you set it.

## Naming

Every asset's name starts with the wiki's host as `url` gives it, so two wikis never share an asset. Shelves, books, chapters and pages are named by their BookStack IDs, which stay the same when they are renamed or moved, for example `mrn://asset/page/bookstack/"wiki.example.com".42`. Absolute links between pages resolve when they point at the address in `url` or at the address BookStack reports as its own.

## What is read

Discovery never reads page revisions, comments, the audit log, users or roles. A page answer from the API also carries its comments; the plugin discards them unread. People appear only as display names, as an item's owner, creator and last editor, and email addresses are never read. A book that comes back empty loses the pages Marmot had of it, since a token that may no longer see them looks the same as pages somebody deleted. A run stops after `max_pages` pages and keeps up to 128 KiB of each page's text.

The trigger passes a page's name to the task only as untrusted detail. Every write names the task run, chat turn or MCP call behind it in the page's revision changelog, a created page ends with a footer naming the same, and deleting a created page needs the receipt the creation returned, so it works only on pages the tools made. Deleted pages go to BookStack's recycle bin.
