The Mixpanel plugin catalogues one Mixpanel project: the event types its Lexicon describes, each with its properties as a schema, the project's profile properties as one schema, its saved funnel reports and its cohorts. The project contains each of them. A property's type, description, display name, hidden and dropped flags and allowed values come from Lexicon, and an event's Lexicon tags become asset tags.

## Before you start

Create a service account in Mixpanel under **Organization settings > Service accounts** and give it the Analyst role on the project, which can read Lexicon, saved reports and cohorts. The plugin changes nothing, so it needs no Admin or Owner role. On a project with classified data, the service account also needs access to classified data, or classified properties are left out. Set the data residency to match the project: US, EU or India.

## Naming

Event types are named by their event name within the project, for example `mrn://asset/event-type/mixpanel/1234567.added-to-cart`. Asset names are lowercased with spaces turned into dashes, so when two event names differ only in case or spacing, only the first in sort order is catalogued and the run logs a warning. Saved funnels and cohorts are named by their Mixpanel IDs.

## Limits

Mixpanel's Lexicon Schemas API returns only events that have a schema: one uploaded through the API or a CSV import, or one Mixpanel created when someone edited the event in Lexicon. Events Mixpanel has only seen in traffic are not catalogued until they have one. Saved funnels are the only reports Mixpanel's API lists, and it gives neither the events a funnel or cohort uses nor boards, so the plugin draws no lineage from events to reports or cohorts. Warehouse imports are not catalogued, because the API does not say which warehouse table an import reads.

The plugin never reads profiles, raw events, exports, report results, cohort members or cohort sizes. It leaves out the contact email addresses Lexicon keeps on an event and the example values a schema may hold; the teams Lexicon names as an event's contacts are kept as its owners.
