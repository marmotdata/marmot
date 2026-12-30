The Freshdesk plugin catalogues a Freshdesk account: the knowledge base's solution categories, folders and published articles, and the configuration behind Freshdesk support, such as groups, ticket fields, products, SLA policies and automation rules. A category contains its folders, a folder its nested folders and articles, and a product contains the groups its mailboxes route tickets to. Each SLA policy feeds the groups it applies to. Each article's text becomes its documentation, up to 128 KiB, its tags become tags and its author is its owner.

## Customer and people data

Tickets and contacts are never catalogued. Of people, the plugin keeps only agents' display names: each article's author and, when `include_group_agents` is on, each group's agents and escalation contact. It never keeps email addresses, phone numbers or other agent details. The choices of the requester, agent and company ticket fields are left out, since they are people and customers. Automation rules are catalogued by name and the ticket properties they watch, without their conditions or actions, which can hold email text, customer addresses and webhook credentials. SLA policies leave out the companies they apply to and the agents they escalate to, and mailboxes are read only for the product and group they link. Draft articles are left out unless `include_drafts` is on. A solution folder that only selected companies, contact or company segments or bots may see is left out with its articles and the folders in it.

The ticket trigger reads only a ticket's number, group, status, priority, type and subject; the subject travels as untrusted detail.

## Before you start

Sign in with the API key of a Freshdesk agent, from **Profile settings** in Freshdesk. Groups, products, mailboxes, SLA policies and automation rules are admin-only APIs, so use an admin's key, or turn off `include_groups`, `include_products`, `include_sla_policies` and `include_automations` for an agent's key. Every Freshdesk API call counts towards the account's per-minute rate limit, which the plugin waits out when Freshdesk says it is used up.

## What the tools may change

Ticket tools act only on tickets in the groups listed in `tools.groups`, and move tickets only to those groups. The article tool edits only articles in the folders listed in `tools.folders` and leaves an article's status as it is, so an edit to a published article is live at once. The tools leave out what discovery does: an article in a folder for only some is missing from search, and the article tool answers for it as if it weren't there, unless `tools.folders` names its folder. Searching makes one more request for each folder the articles found are in, and for each folder above it. No tool replies to a customer, deletes anything or publishes an article.
