The Guru plugin catalogues a Guru workspace: the collections your token can read, their folders and the knowledge cards in them. Each collection contains its top-level folders, each folder its subfolders and cards, and a card that sits in no folder belongs to its collection directly. A card can sit in several folders, so it can have several parents. A card that links to another catalogued card draws a `REFERENCES` edge to it. Each card's text, converted to Markdown, becomes its documentation, and its verification state shows which knowledge is trusted and which is due for review.

## People data

The plugin keeps only display names: each card's owner, its verifiers (people or groups) and the person who last verified it, and you can turn those off. Guru sends email addresses with every person, and the plugin drops them before anything leaves it. Comments, analytics, card collaborators, user lists and collection tokens are never read. Of the workspace's groups only their size and which collections they may see is read, and neither is kept. Archived cards are left out, and drafts are never listed.

## Before you start

Create an API token on the **API access** page of Guru's **Apps and integrations** settings. A user token signs in with the user's email address as the username and sees what that user can see. A collection token signs in with its collection's ID and reads only that collection. A collection token is read-only, so tools that verify cards or change their content need a user token. Verifying a card also needs a user who is one of its verifiers.

## Content only some may see

Everyone who can view assets in Marmot sees what the plugin catalogues, so it leaves out private cards and the collections that only some may see, with all that's in them. A line in the run says how many. Something limited later leaves the catalog with the next run, and what people wrote on it in Marmot is put away and comes back with it. The tools and the trigger leave out the same, and answer for a limited card as if it weren't there.

A collection is catalogued when a group with access to it holds more than half of the workspace, but search and assistants read its cards only when it is shared with **All Members** itself. One shared with smaller groups or with people alone is left out. In Guru, access to a folder only adds people to those who may see the whole collection, so folders aren't looked at: a folder that's open to everyone in a limited collection is left out with it.

Where Guru doesn't let the token list the workspace's groups or a collection's access, the collection is catalogued and the text of its cards stored, but search and assistants don't read that text, and `text_closed_reason` in each card's metadata says why. The tools and the trigger go on working. To open the texts, use a user token of someone who may list both, or an account that sees only what everyone may and turn on `include_limited`, which catalogues every collection the token can read. Private cards stay out either way. The check takes one request for each collection and one for the groups, in each run and poll of the trigger, and two requests for a tool call on a card.

## Limits

Any failed read fails the whole run, so a denied read never wipes metadata or reads as a removal. Cards that sit in no folder are found with one search across the workspace, and cards of collections you do not catalogue are dropped as they arrive. Up to 128 KiB of each card's text is kept. A rate-limited request is retried after Guru's `Retry-After`, up to a minute.
