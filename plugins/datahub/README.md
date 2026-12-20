The DataHub plugin imports a DataHub catalog, with its glossary and the lineage between entities, so you can move to Marmot without losing what has been catalogued there. Each entity is catalogued as the technology it belongs to, not as a DataHub thing: a Snowflake table in DataHub becomes a Snowflake asset, addressed exactly as Marmot's own Snowflake plugin would address it, so a later native run enriches the imported asset instead of creating a copy.

The plugin reads DataHub's GraphQL API and only ever sends queries. It never writes to DataHub.

## Connecting

Create a personal access token in DataHub under **Settings → Access Tokens**. The token needs to read the entities you want to import.

Set `url` to DataHub's GraphQL address. Through the DataHub frontend that is `https://<host>/api/v2/graphql`; on GMS give the GMS address, such as `http://datahub-gms:8080`, and the plugin adds `/api/graphql`. Links back to DataHub use the same host; when the web address differs, as it does when you point the plugin at GMS, set `ui_url`.

## What it imports

| DataHub entity | Marmot asset |
|---|---|
| Dataset | The table, view, topic or file under its platform's provider, with schema fields, descriptions, tags, glossary terms, owners and domain |
| Container | The database, schema, catalog, bucket, project, workbook or workspace it stands for |
| Dashboard and chart | The dashboard, chart, tile or look |
| Data flow and data job | The pipeline and its tasks |
| ML model | The model |
| Glossary term group and term | Marmot glossary terms, with each group above its terms |

A description someone edited in DataHub wins over the ingested one, as it does in DataHub itself. Owners are recorded by display name under `owners` and the DataHub domain under `domain`. Glossary terms assigned in DataHub are assigned to the asset in Marmot and listed under `glossary_terms`. Every asset carries the entity's URN, platform, environment and custom properties under `datahub`, and a link back to its DataHub page.

Narrow the import with `platforms` (such as `snowflake` or `looker`), `domains` (by name or URN) and `containers` (by name or URN, covering everything below them). The glossary is always imported in full, as it belongs to no platform.

## Naming

Datasets keep the name the native plugin uses. DataHub's `urn:li:dataset:(urn:li:dataPlatform:snowflake,analytics.public.orders,PROD)` becomes `mrn://asset/table/snowflake/analytics.public.orders`.

| DataHub platform | Provider | Dataset path |
|---|---|---|
| `snowflake`, `redshift`, `postgres` | Snowflake, Redshift, PostgreSQL | database, schema, table |
| `bigquery` | BigQuery | project, dataset, table |
| `mysql`, `hive`, `glue` | MySQL, Hive, Glue | database, table |
| `databricks` | Unity Catalog | catalog, schema, table |
| `kafka` | Kafka | topic |
| `s3`, `gcs` | S3, GCS | bucket |
| `looker` | Looker | project and view, or model and explore |
| `tableau` | Tableau | project path, workbook and name |
| `powerbi` | Power BI | semantic model id and table |
| `dbt` | DBT | database, schema, model |
| `airflow` | Airflow | DAG, and DAG and task for a data job |

Dashboards, charts and containers follow the same plugins: a Looker dashboard is `Dashboard` named by its id, a Snowflake schema is `Schema` named `database.schema`, an Airflow DAG is `Pipeline` named by its DAG id. A platform instance is removed from the front of a dataset's name, as Marmot's plugins have no instance in their names.

A dbt source is the warehouse table it reads, so it is not imported as an asset of its own: its lineage lands on the warehouse table DataHub links it to.

Marmot's S3 and GCS plugins catalogue buckets and nothing below them, so an S3 or GCS dataset lands on its bucket and lineage through it lands there too. Turn on `include_object_paths` when nothing else catalogues those paths, to import each one as an `Object` asset.

An entity whose platform has no Marmot plugin, or whose kind that plugin does not catalogue, keeps the provider `DataHub` with the DataHub platform as the first level of its name, for example `mrn://asset/table/datahub/teradata.sales.orders`.

## Zones

DataHub records an environment, such as `PROD`, on datasets, data flows, data jobs and ML models. Map each environment to the zone its native plugin uses with `env_zones`, for example `{PROD: prod}`. Containers take the environment DataHub records in their properties. Entities with no environment, such as dashboards, and environments `env_zones` does not list, use the `zone` setting.

## Lineage

Lineage comes from each imported entity's upstream relationships in DataHub, between entities this run imported:

| From | To | Edge |
|---|---|---|
| Dataset, chart or dashboard | Dataset, chart, dashboard or ML model | `DEPENDS_ON`, with column lineage from DataHub's fine-grained lineage |
| Dataset | Data job that reads it | `FEEDS` |
| Data job | Dataset it writes | `PRODUCES` |
| Container, data flow or dashboard | Entity directly inside it | `CONTAINS` |

Column lineage a data job records between its inputs and outputs becomes a `DEPENDS_ON` edge between those datasets with the job as the edge's job.

## Tools

| Tool | What it does | Risk |
|---|---|---|
| `get_entity` | Returns the summary DataHub shows for one entity by URN: name, platform, description, owners, tags, glossary terms, domain and a link to its page | Read only |

There are no write tools.

## Moving off DataHub

Run the plugin on a schedule for as long as the move takes. Each run brings across what changed, and anything written in Marmot survives: an edited description is stored apart from the imported one, and tags, owners and glossary terms added in Marmot are kept. When a native pipeline catalogues the same system, it takes over the imported assets because they share an MRN. When you are done, stop scheduling the import; the imported assets stay as they are. Do not use `marmot ingest --destroy`: it deletes every asset the pipeline ever created, including ones another pipeline has since taken over.

An entity removed or soft deleted in DataHub is no longer imported, so the next run withdraws its asset.
