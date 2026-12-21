The Snowplow Iglu plugin catalogues a schema registry: each vendor, and each self-describing schema with its SchemaVer versions and the fields of its latest version. Nested objects become dotted fields, with each field's type, description, whether it is required, its enum values, maximum length and format. The registry can be an Iglu Server, a static Iglu repository such as Iglu Central, or a directory in Iglu's layout where the pipeline runs. Each vendor contains its schemas. When you say which warehouse a Snowplow pipeline using the registry loads into, each schema feeds the table or columns Snowplow's loader creates for it.

Example payloads and default values in schemas are never read, so sample data written into a schema's `examples` stays out of the catalog.

## Before you start

An Iglu Server returns its public schemas to anyone. To catalogue private schemas too, give the plugin an API key with read access to their vendor, created with the server's `/api/auth/keygen` endpoint; a read key is enough.

A static repository has no listing API. Iglu Central and repositories built the same way publish an index at `/schemas`, which the plugin reads; for any other static repository, list the schema versions to read in `schema_keys`. Use `filter` to narrow a large registry by `vendor/name`, for example `^com\.acme/` to read only your own schemas from Iglu Central.

## Naming

A schema is named by its vendor, name and format, for example `mrn://asset/schema/iglu/"com.acme".checkout.jsonschema`, and a vendor by its name. Set `zone` when you catalogue more than one registry.

Warehouse names follow Snowplow's loaders. On Snowflake, BigQuery and Databricks every event lands in the `events` table of the atomic schema, with a column per schema and major version: `unstruct_event_com_acme_checkout_1` when the schema is sent as an event and `contexts_com_acme_checkout_1` when it is sent as an entity. A registry does not say which way a schema is used, so the lineage names both columns. Vendor and name are turned into snake case, so `com.acme/addToCart` becomes `com_acme_add_to_cart`. Snowflake names are upper case. BigQuery Loader 1.x, and 2.x in legacy mode, put the full version in the column, such as `_1_0_0`; turn on `warehouse.legacy_column_names` for those. On Redshift each schema and major version has its own table, such as `atomic.com_acme_checkout_1`.

Tables are named the way the warehouse's own plugin names them: `database.schema.events` for Snowflake, `project.dataset.events` for BigQuery and `catalog.schema.events` in Unity Catalog for Databricks. Set `warehouse.zone` to the zone that plugin uses. Where the warehouse plugin also catalogues the table, its description, schema and metadata win.
