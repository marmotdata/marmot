The Amplitude plugin catalogues one Amplitude project: the event types in its tracking plan with their planned properties as schemas, the project's user properties, its saved charts and its cohorts. The project contains everything the plugin catalogues. Each chart and cohort depends on the event types it uses, so you can see what a change to an event would affect. Properties classified as PII in Amplitude are marked as personal data, and so are properties whose names suggest an email address, phone number or IP address.

## Before you start

Copy the project's numeric ID, API key and secret key from **Organization settings > Projects** in Amplitude. The keys sign in to the Taxonomy API, which every plan includes, and to the Behavioral Cohorts API, which some plans include only as an add-on. On a plan without it, turn cohorts off.

Saved charts come from Amplitude's Developer API, which takes a personal access token instead of the project keys. Create one with the `analytics:read` scope and add it to the pipeline to catalogue charts; without it the plugin skips them. Pick the EU data region for a project stored in Amplitude's EU data centre.

## Naming

Event types are named by the project ID and the event name, for example `mrn://asset/event-type/amplitude/424242.sign-up`. Marmot folds case and spaces in names, so when two event types differ only in those, such as `Sign Up` and `sign up`, each gets a short hash of its exact name after a `~`.

## Limits

Amplitude has no public API that lists dashboards, so dashboards are not catalogued, and the API that lists charts does not say which dashboards they are on. Event-streaming destinations and warehouse imports are not read either, so the plugin draws no lineage to warehouse tables. Event types and user properties that Amplitude hides or has deleted are not returned by its API. Each event type's properties and each chart's definition cost one request, counted against Amplitude's hourly API limits.

The plugin never reads users, user activity, raw events, chart results or cohort members, and never exports anything. Owners appear only by name: an owner or chart creator that Amplitude gives as an email address is left out. A cohort's conditions are summarised by the events, counts and kinds of property filter they use, never the values those filters match. Its size is recorded as a statistic.
