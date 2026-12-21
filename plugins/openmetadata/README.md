The OpenMetadata plugin imports a whole OpenMetadata instance, with its glossary and the lineage between entities, so you can move to Marmot without losing what has been catalogued there. Each entity is catalogued as the technology it belongs to, not as an OpenMetadata thing: a table under a Postgres service becomes a PostgreSQL asset, addressed exactly as Marmot's own PostgreSQL plugin would address it. Entities only come across when Marmot already has an asset type that means the same thing; technologies Marmot has no plugin for yet, such as Snowflake or Looker, keep their own provider name.

It works with OpenMetadata 1.4 or newer. Fields an older server does not know are dropped after the first call, and entity kinds it predates (drives, API collections and so on) are skipped without failing the run.

## Getting a token

For a bot, open **Settings → Bots** in OpenMetadata, pick a bot such as `ingestion-bot` and copy its token. For a user, open **Settings → Members**, pick the user and create a personal access token. The token needs read access to the entities you want to import.

## Moving off OpenMetadata

Run the plugin on a schedule for as long as the move takes. Each run brings across what changed, and anything written in Marmot survives: an edited description is stored apart from the imported one, and tags, owners and glossary terms added in Marmot are kept.

When you are ready to catalogue a system directly, add its own pipeline. Imported and native assets share an MRN, so the native run takes over the existing assets rather than creating copies. When you are done, stop scheduling the import; the imported assets stay as they are. Do not use `marmot ingest --destroy`: it deletes every asset the pipeline ever created, including ones another pipeline has since taken over.

## Zones and merging

The MRN path is the OpenMetadata name below the service, trimmed to the levels the native plugin uses: MySQL names a table `<database>.<table>`, BigQuery `<project>.<dataset>.<table>`, and so on. Map each OpenMetadata service to the zone of its native plugin with `service_map`, for example `{prod-postgres: prod-eu}`. An unmapped service passes its connection address as a host hint and Marmot picks the zone that owns it; with neither, two services holding the same table merge into one asset, and the run logs what it merged.

Databricks tables, views and catalogs are filed under Unity Catalog, and Power BI, Kafka Connect and dbt Cloud entities under those plugins' own providers, so they merge with what the native plugins catalogue. Earlier releases used `Databricks`, `PowerBI`, `Kafka` and `DBT`. On the first run after upgrading, an asset under an old name moves to its new name and keeps everything added to it in Marmot. If the native plugin has already catalogued the same object, the old asset stays as it is and the run warns, so you can merge the two.

## Glossary

Each glossary becomes a term with its terms under it, named by their OpenMetadata fully qualified name. Related terms are linked both ways, and a term assigned to an entity is linked to its asset. Links are only added: a link removed in OpenMetadata stays in Marmot until someone removes it there.

## Lineage

Each edge between two imported assets becomes a `DEPENDS_ON` edge. The pipeline OpenMetadata recorded as moving the data becomes the edge's job, and the column lineage comes across with it, including any transformation OpenMetadata recorded.

Object storage comes across as the bucket alone, because Marmot's S3, GCS and Azure Blob plugins catalogue buckets and nothing below them. Turn on `include_container_prefixes` when nothing else will catalogue a bucket. Drives come across in full, as the Google Drive plugin catalogues them as trees too.
