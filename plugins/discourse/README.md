The Discourse plugin catalogues a Discourse forum through its REST API: its categories and subcategories, its tags and tag groups, its groups, and the topics worth keeping as knowledge, with each topic's first post converted to Markdown as documentation. Those topics are wiki topics, pinned topics and the banner topic from every category, and every topic in the categories you list, optionally only those with certain tags. A parent category contains its subcategories, each category its topics, each tag group its tags and each tag the topics that carry it, and a topic that links to another catalogued topic draws a `REFERENCES` edge to it. Marmot tasks get tools to search, create, tag and reply to topics in the categories you list, and a trigger that starts a task when a topic is created in a watched category.

## Before you start

A public forum can be read without an API key. Otherwise create one under **Admin**, **Advanced**, **API keys**: for discovery choose **Read-only** scope and a single user, the account whose view of the forum you want to catalogue, and leave `api_username` empty. Reading tag groups needs a staff account; turn off tags and tag groups if the key's user is not staff. Tools need a key with write access, such as a **Granular** key allowing topics and posts to be written, and act as that key's user. Withdrawing a created topic closes and unlists it, which only a moderator or admin may do, and setting tags needs a user allowed to tag topics.

Tools work only in the categories listed under **Categories** in the pipeline's **Tools** settings (`tools.categories`), which is empty unless you set it, for example `support` or `engineering/runbooks`.

## Naming

Every asset's name starts with the forum's host as `url` gives it, so two forums never share an asset. Categories, tag groups and topics are named by their Discourse IDs, which stay the same when they are renamed or moved, for example `mrn://asset/topic/discourse/"forum.example.com".1234`; tags and groups are named by their names.

## What is read

Discovery never reads replies, private messages or the tags used only on private messages, and leaves out unlisted topics and the "About the category" topic whose text is the category's description. Categories only some groups may read are left out with their topics and subcategories unless you turn them on. Tag groups limited to some groups are left out with the tags found only in them, and so are groups that only their members, owners or staff may see. Something limited later leaves the catalog with the next run, as do topics past `max_topics`. A tag used only in restricted categories, and in no limited tag group, still shows by name. Something that somebody wrote on in Marmot before it was limited stays, with its last name, description and metadata, until somebody deletes it. For people it keeps only the display names of group members, and only when you turn member listing on and everyone may see them, up to 50 per group by default. Email addresses are never read.

The trigger passes a new topic's title to the task only as untrusted detail. Tools never touch a private message, break every @-mention so nothing they post notifies anyone, and add a footer naming the task run. Withdrawing a created topic closes and unlists it, needs the receipt the creation returned, and so works only on topics the tools made.
