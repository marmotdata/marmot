The Collibra plugin imports the communities, domains and assets of a Collibra Platform tenant over the Core REST API 2.0, with each asset's attributes, status, tags and the people responsible for it. Business Term assets become glossary terms under a term for their domain and its communities, related to each other and linked to the assets they describe. Lineage comes from Collibra relations whose role says data flows from one asset to another, such as `is source for`: each becomes a `FEEDS` edge, and a relation between two columns becomes column lineage on the edge between their tables.

## Before you start

The plugin signs in with basic authentication, as a Collibra user, or with a JSON Web Token from an identity provider that Collibra is set up to trust for the REST API. The user, or the user the token maps to, needs read access to the communities to import, their domains and assets, and to users and user groups, so responsible people can be named.

## Naming

Collibra describes systems that Marmot often catalogues itself, so a database, schema, table or view that Edge registered is named the way that system's plugin names it, and both merge into one asset. Edge gives these assets full names such as `snowflake_prod>ANALYTICS>RAW>ORDERS`, starting with the system or connection they came from. Map each system to its technology in `connection_technologies`, for example `snowflake_prod: snowflake`, and to the zone of its own pipeline in `connection_zones`. The ORDERS table in that example then becomes `mrn://asset/table/snowflake@<zone>/analytics.raw.orders`. A system with no entry takes its technology from the `Technology` attribute of the asset or of the database above it. A schema or database that the system's own plugin catalogues no asset for, such as a PostgreSQL schema, is left out, and Column assets become the columns of their table.

Every other asset, and a technical asset whose technology is not known, stays under Collibra, named by its type, the communities and domain that hold it and its full name. Communities and domains are catalogued as assets too.

`attach_only` is on by default. Collibra usually sits above warehouses whose own pipelines already run, so for databases, schemas, tables and views the plugin only adds Collibra's descriptions, owners, tags and glossary links to the assets those pipelines catalogue, and creates none. Turn it off to catalogue them from Collibra alone.

## Limits

People are recorded by full name and user groups by name. Email addresses, user names, user IDs and other contact details are never read into Marmot, and a user without a first or last name is left out. Attributes whose name or value suggests a credential are left out. The graph that Collibra's technical lineage service builds is not read, only relations between assets; change the lineage roles when your operating model uses other relation types.
