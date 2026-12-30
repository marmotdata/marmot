The Coda plugin catalogues the docs your Coda API token can reach: the workspace and folder each doc sits in, the doc's pages with their text as documentation, and its tables and views. A table's columns become its schema, with each column's format, whether a formula calculates it, the options of a select column and the table a lookup column points at. A workspace contains its folders, a folder its docs, a doc its top-level pages, tables and views, and a page the pages nested under it. A view draws a `DEPENDS_ON` edge from the table it shows, and a lookup column draws a `REFERENCES` edge to the table it points at, across docs when both are catalogued in the same run.

Discovery never reads a row. A doc keeps its owner's display name and never their email address; page authors and editors, comments and formulas are not read, and whom a doc is shared with is checked but never kept. Each page's text is exported as Markdown, up to 128 KiB a page, with email addresses removed. The row preview is off until you turn it on, and leaves out person and email columns when it is on.

## Before you start

Create an API token in Coda under **Account settings**, then **API settings**. The token reads what its user can see, so use an account with access to the docs you want to catalog, or restrict the token to those docs. Docs that only some may see are left out; see [Content only some may see](#content-only-some-may-see). Coda starts a page export with a write request, so to catalogue page text the token needs read and write access to the docs, not read access alone. A doc ID is the part of a doc's URL after `_d`.

Tools change only the docs listed under `tools.docs`, which is empty unless you set it. They add rows to tables, change cells and delete rows the add tool made, proven by a receipt tied to the token. They never write calculated, person, email, button, image, attachment or canvas columns, and there is no tool to push a button, since a button's action can do anything.

## Content only some may see

Everyone who can view assets in Marmot sees what the plugin catalogues, so a doc that only some may see is left out with its pages and tables, and a line in the run says how many were. Something limited later leaves the catalog with the next run, and what people wrote on it in Marmot is put away and comes back with it. The tools, the trigger and the row preview leave out the same: they answer for a limited doc as if it weren't there.

A doc counts as open when it's shared with its workspace, with its owner's email domain or with anyone. A doc shared with people or groups alone is left out, whatever the size of the group, which Coda doesn't tell.

Where Coda keeps a doc's sharing from the token, the doc is catalogued and the text of its pages stored, but search and assistants don't read that text, and `text_closed_reason` in each page's metadata says why. The tools, the trigger and the preview go on working. To open the texts, use a token of a user who may see whom docs are shared with.

Coda's API doesn't document whether a doc's sharing list includes people who see it through its folder. A doc that is open only through its folder may be left out. Share the doc itself with the workspace, or use an account that sees only what everyone may and turn on `include_limited`, which catalogues every doc the token can reach.

This takes one request for each doc in a run, and two for each tool call, preview and doc in a poll of the trigger. Coda allows 100 reads in six seconds.

## Limits

Coda queues every change and applies it a few seconds later. Tools wait until Coda says a change is applied, up to a minute, and report a change still queued after that as not applied. When Coda refuses a request for its rate limit, the plugin waits as Coda asks, or backs off, and sends it again. Any failed read fails the whole run, so a denied read never wipes metadata or reads as a removal.

Discovery makes two requests per table and one per view, and exporting a page takes three requests or more, so a doc with many pages spends most of a run on exports; turn off page text to skip them. Coda's API does not say which doc a cross-doc sync table or sync page comes from, so they get no lineage to their source. A select column keeps at most 50 options.
