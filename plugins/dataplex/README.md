The Dataplex plugin imports the entries, aspects, business glossaries and lineage of Google Cloud Dataplex Universal Catalog. Entries Dataplex keeps for Google Cloud resources, such as BigQuery tables and Cloud Storage buckets, add their overview, columns, contacts and custom aspects to the assets the native plugins catalogue, while custom entry groups and their entries become Dataplex assets of their own. Glossaries become glossary terms, with categories as parent terms, related and synonym terms as related terms, and links to the assets each term is attached to. Lineage comes from the Data Lineage API: each process becomes an asset with `FEEDS` edges from what it reads and `PRODUCES` edges to what it writes, and column-level links ride on a `DEPENDS_ON` edge between the tables.

## Required permissions

Grant the service account, or the principal Marmot's identity federates to, `roles/dataplex.catalogViewer`, which covers entries, entry groups, entry links and glossaries, and `roles/datalineage.viewer` on each project. Entries are read through Dataplex's own entries API, so the principal needs no access to the BigQuery tables or buckets they describe.

## Naming

An entry's fully qualified name decides where it lands. `bigquery:project.dataset.table` becomes `mrn://asset/table/bigquery/project.dataset.table`, the table the BigQuery plugin catalogues, and `gcs:bucket` the Cloud Storage bucket. Pub/Sub topics and subscriptions, Bigtable and Spanner tables, Cloud SQL for MySQL and PostgreSQL tables and Dataproc Metastore tables land on the assets of the Pub/Sub, Bigtable, Spanner, MySQL, PostgreSQL and Hive plugins in the same way, and lineage to a Cloud Storage path lands on its bucket. BigQuery routines, Vertex AI resources and other systems with no native counterpart stay under Dataplex.

By default these entries are only added to assets another pipeline already holds, because Dataplex lists every resource in a project, including ones the native pipeline filters out. Turn off `attach_only` to create them when no native pipeline runs. Map each project to the zone of its native pipeline in `system_zones` when those pipelines set a zone.

## Limits

A run fails, naming the locations, when Dataplex answers a listing without some locations it could not reach, so an outage never withdraws the assets and terms kept there.

Contacts are recorded by name only: an identity's ID, usually an email address, and any address written into a name are left out. Custom aspects whose field names or values suggest a credential are left out, as are column-level aspects and Dataplex's own usage, storage, data quality and data profile aspects, which change as data is written. Lineage processes are read without their attributes, which can hold SQL.
