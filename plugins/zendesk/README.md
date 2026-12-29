The Zendesk plugin catalogues a Zendesk account: each brand's help center with its categories, sections and published articles from Zendesk Guide, and the configuration behind Zendesk Support, such as groups, ticket fields and forms, macros, triggers, automations, SLA policies and views. A brand contains its help center and the ticket forms it offers, a help center contains its categories, a category its sections, and a section its nested sections and articles. Each article's text becomes its documentation, up to 128 KiB, its labels become tags and its author is its owner.

## Customer and people data

Tickets are never catalogued. Of people, the plugin keeps only the display name of each article's author; it never reads email addresses, phone numbers or other user details. Macros, triggers, automations and views are catalogued by name and description, without their conditions or actions, since a macro's actions can hold the text of a reply to a customer. Macros and views limited to one agent or some groups are left out, and so are articles limited to a user segment. Something that somebody wrote on in Marmot before it was limited stays, with its last name, description and metadata, until somebody deletes it. Draft articles are left out until they are published.

Ticket content is read only by the ticket tool, and only when `tools.read_tickets` is on, for tickets in the groups or brands listed in `tools.groups` and `tools.brands`. That tool returns people by display name only and leaves out attachments and the address and location Zendesk records with each comment.

## Before you start

Create an API token in Admin Center, under **Apps and integrations > APIs > Zendesk API**, and sign in with it and the email of the agent it belongs to. An admin is needed to read SLA policies and the incremental ticket export the urgent ticket trigger uses; an agent can read everything else the plugin catalogues. SLA policies need a plan that offers them, so set `include_sla_policies: false` on one that does not.

An OAuth access token for the account works in place of an API token.

Help centers of brands other than the account's own are read from each brand's subdomain on zendesk.com, with the same sign-in.

## What the tools may change

Ticket tools act only on tickets whose group or brand is listed in `tools.groups` or `tools.brands`, and send Zendesk's safe update stamp so a ticket changed after the plan is never overwritten. Article tools only write drafts in the sections listed in `tools.sections`, and creating one needs `tools.permission_group_id`, the Guide permission group a new draft gets. No tool publishes an article or writes to a customer.

The article tools leave out what the catalog leaves out: an article limited to a user segment, in a listed section too, and a draft outside the listed sections are answered for as if they weren't there. A help center that only agents can open stays closed to the article tools.
