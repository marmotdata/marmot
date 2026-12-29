The Guru plugin catalogues a Guru workspace: the collections your token can read, their folders and the knowledge cards in them. Each collection contains its top-level folders, each folder its subfolders and cards, and a card that sits in no folder belongs to its collection directly. A card can sit in several folders, so it can have several parents. A card that links to another catalogued card draws a `REFERENCES` edge to it. Each card's text, converted to Markdown, becomes its documentation, and its verification state shows which knowledge is trusted and which is due for review.

## People data

The plugin keeps only display names: each card's owner, its verifiers (people or groups) and the person who last verified it, and you can turn those off. Guru sends email addresses with every person, and the plugin drops them before anything leaves it. Comments, analytics, card collaborators, user lists and collection tokens are never read. Archived cards and private cards are left out, and drafts are never listed. The tools and the trigger leave private cards out too, and answer for one as if it weren't there. Something that somebody wrote on in Marmot before it was limited stays, with its last name, description and metadata, until somebody deletes it.

## Before you start

Create an API token on the **API access** page of Guru's **Apps and integrations** settings. Everyone who can view assets in Marmot sees what the plugin catalogues, and it does not look at who may see a collection or folder, so use an account that sees only what everyone may. A user token signs in with the user's email address as the username and sees what that user can see. A collection token signs in with its collection's ID and reads only that collection. A collection token is read-only, so tools that verify cards or change their content need a user token. Verifying a card also needs a user who is one of its verifiers.

## Limits

Any failed read fails the whole run, so a denied read never wipes metadata or reads as a removal. Cards that sit in no folder are found with one search across the workspace, and cards of collections you do not catalogue are dropped as they arrive. Up to 128 KiB of each card's text is kept. A rate-limited request is retried after Guru's `Retry-After`, up to a minute.
