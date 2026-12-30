The PostHog plugin reads the PostHog REST API and catalogues each project with its event definitions, the properties seen on each event, the project's event and person property schemas, saved insights, dashboards, cohorts, feature flags, data warehouse tables and saved views, and batch exports. Each event feeds the insights whose queries read it, and each insight feeds the dashboards it is on. Warehouse tables synced from a database, and tables over files in an S3 bucket, are fed by that table or bucket; saved views are fed by the tables and views they read; and each batch export produces the table or bucket it writes.

## Required permissions

Create a personal API key in PostHog under **Settings > Personal API keys**, limited to the organizations or projects to catalogue, with these read scopes: `organization:read`, `project:read`, `event_definition:read`, `property_definition:read`, `insight:read`, `dashboard:read`, `cohort:read`, `feature_flag:read`, `warehouse_table:read`, `warehouse_view:read`, `external_data_source:read` and `batch_export:read`. A scope can be left out when its part of the catalog is turned off. The plugin needs no `person:read`, `session_recording:read` or `query:read`.

The write tools need `event_definition:write` for event descriptions and the verified mark, and `feature_flag:write` for switching flags. They also only act on the projects listed in `tools.event_projects` and the flags listed in `tools.feature_flags`, so a key with write scopes changes nothing until you list something there. Event descriptions and the verified mark need a PostHog plan that includes them. PostHog records the key's owner as the person who made a change.

## Naming

Events and insights are named by their PostHog IDs inside the project, for example `mrn://asset/event/posthog/12345.<definition-id>`, because event names are case-sensitive and may hold spaces. Feature flags are named by key and warehouse tables and views by their HogQL name.

Source tables and destinations are named the way their own plugin names them, so lineage lands on assets those plugins catalogue: PostgreSQL, MySQL, SQL Server, Redshift and Snowflake warehouse sources, S3 buckets behind self-managed tables, and Snowflake, PostgreSQL, Redshift, BigQuery, Databricks (as Unity Catalog) and S3 batch export destinations. A database reached by host carries its host and port, so Marmot can pick the zone that owns that address. Sources Marmot has no plugin for, such as Stripe or HubSpot, and BigQuery exports whose project comes from an integration get no upstream or downstream edge.

## Limits

The plugin never reads persons, sessions, recordings, event payloads or example property values. People appear only as the display name of an owner or creator, a cohort is catalogued without its members or size, and a flag's rollout summary counts its property filters without the values they match. Insight results are read only by the `get_insight_result` tool, from PostHog's cache. Reading the properties of each event costs one request per event, so turn it off for projects with many events. A read that fails for one project or object type fails the run, so a missing scope never empties what the catalog holds.
