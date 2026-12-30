The Intercom plugin catalogues an Intercom workspace's help centers and the configuration behind its support inbox. Each help center holds its collections, a collection holds the sections nested in it, and each holds its published articles, drawn as `CONTAINS` lineage, with each article's text attached as documentation. Teams, tags, the conversation data attributes (as the columns of one schema asset) and ticket types (with their attributes as columns) sit beside them.

## Before you start

Create an app in the Intercom Developer Hub and copy its access token from the app's **Authentication** page. Give the app the read permissions for articles and help centers, admins, teams, tags, data attributes and ticket types. The tools that write also need write access to conversations and articles, and reading a conversation needs read access to conversations.

A workspace hosted in Intercom's EU or Australian region answers only on that region's API, so set the region to match.

Everyone who can view assets in Marmot sees what the plugin catalogues, and an access token reads the whole workspace, whoever created it. The plugin therefore leaves out an article whose audience in the Help Center is a chosen one, which Intercom calls restricted; an article for all users, all leads or all visitors stays. `search_articles` leaves out the same articles, and the tools for drafts answer for one outside `tools.collections` as if it weren't there. If Intercom names no audience for an article, or the article is a draft, it is catalogued, but search and assistants do not read its text, and the article's `text_closed_reason` says what opens it. An asset with a closed text gets no description made from it. Turn on `include_limited` to catalogue every article and open all the texts. Internal articles are never read.

## Naming

Assets are named by their Intercom IDs under the workspace's ID, so renaming an article or a team keeps everything people added to it in Marmot. Intercom nests collections inside each other; a top-level collection is a Collection asset and every collection nested in another is a Section. Moving a collection between those levels makes it a new asset.

## What is read

Conversations, contacts and companies are never catalogued, and nothing counts them. Teammates appear only by display name, as article owners and team members; their email addresses, job titles and avatars are never read. Draft articles are left out unless you ask for them, and a published article's statistics are not read.
