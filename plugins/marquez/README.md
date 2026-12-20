The Marquez plugin imports what a Marquez server recorded from OpenLineage events: its namespaces, its datasets with their current schema and facets, and its jobs. Each dataset a job reads feeds the job, the job produces the datasets it writes, and a dataset's `columnLineage` facet becomes column lineage on a direct edge from each input dataset to the output. Earlier dataset versions and a job's latest run are left out of the catalog, because they change with every run.

## Before you start

Marquez has no authentication of its own, so the plugin needs only the API's address, such as `http://marquez.example.com:5000`. When a proxy in front of Marquez asks for a bearer token, give the plugin that token. The plugin only reads from Marquez.

## Naming

Datasets and jobs get the MRN Marmot's own OpenLineage endpoint gives the same namespace and name, as the [OpenLineage reference](https://marmotdata.io/docs/Populating/openlineage-reference) lists. A dataset in `postgres://db:5432` named `shop.public.orders` is `mrn://asset/table/postgresql@host=db:5432/shop.public.orders`, the asset the PostgreSQL plugin catalogues, and an Airflow task is `mrn://asset/task/airflow/<namespace>.<dag>.<task>`. Importing Marquez and later sending the same producers' events to Marmot therefore never duplicates an asset. Where a dataset's own plugin also catalogues it, that plugin's description, schema and metadata win.

The host in a dataset's namespace is a hint Marmot resolves to the zone that owns that address. Set `zone` only when every system Marquez records sits in one zone, because a zone replaces the host hint on every MRN and the assets then no longer match the ones the OpenLineage endpoint creates.

Marquez files a job whose run names a parent as `<parent>.<name>`. Airflow and Spark name child jobs that way already. dbt does not, so a dbt model keeps the name dbt sent and its Marquez name is kept in `marquez_name` metadata, which the run history tool takes.
