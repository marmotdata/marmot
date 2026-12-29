The Outline plugin catalogues an Outline knowledge base, on Outline's cloud or self-hosted: its collections, the published documents in them with their text as documentation, and its groups as teams. Each collection holds its top-level documents and each document the documents nested under it, so the catalog keeps Outline's tree, and a document that links to another draws a `REFERENCES` edge to it. Drafts, archived documents and documents in the trash are left out, and so is a private collection with everything in it unless `collections` names it. Something that somebody wrote on in Marmot before it was limited stays, with its last name, description and metadata, until somebody deletes it.

The tools leave out the same: a draft, or a document in a private collection that neither `collections` nor `tools.collections` names, is answered for as if it weren't there. To tell, reading a document reads its collection too, and a search reads the list of collections once. If the key may not list them, a search leaves out what is in a collection no setting names, and the plugin's log says so. The trigger watches the collections it is given.

People appear only by display name, as a document's creator (its owner) and last editor. Email addresses, avatars, view counts and revision history are not catalogued.

## Supported versions

Outline 1.13 and Outline's cloud, which serves the same API. Outline saves a document's edits as a revision about five minutes after the last change, which the document tools rely on to undo a change.

## Before you start

On a self-hosted Outline, or without a connection, create an API key under **Settings > API & Apps** and set `url` to your Outline's address. The plugin sees the collections the key's owner can see, so create it as a member with access to what you want catalogued. Give the key the `read` scope for discovery; tools that change documents need `write`.

On a Marmot with an Outline connection, select **Connect to Outline** to sign in to Outline's cloud with your Outline account instead.

## Limits

With a private collection left out, documents past `max_documents` leave the catalog. Published documents inside an unpublished one are cataloged past `max_documents`, however many there are. The plugin lists each collection's documents with their text, 100 at a time, and keeps up to 128 KiB of each document's text. A rate-limited request (429) is retried after Outline's `Retry-After`, up to a minute.

Only links to the same Outline count as references: relative links and links on the configured or workspace address, such as `https://acme.getoutline.com/doc/orders-pipeline-Z41UmY20ku`.
