The Amundsen plugin reads an Amundsen metadata graph straight from its Neo4j database over Bolt. A Neo4j user with read access to the graph is enough.

Amundsen is a catalogue, so every entry in it describes something that lives somewhere else. Each table is filed under the provider and MRN its own technology's plugin uses, so an Amundsen import and a later native run land on one asset instead of two. The mapping agrees with the OpenMetadata plugin's for the technologies they share.

## What it reads

Tables and views, their columns, owners, tags, badges and programmatic descriptions; dashboards and their charts; read counts as statistics; table to table lineage from `HAS_UPSTREAM` between tables, column lineage from `HAS_UPSTREAM` between columns (carried on the edge between their tables), and dashboard to table lineage from `DASHBOARD_WITH_TABLE`.

No database, cluster or schema assets are created. Those belong to the technology's own plugin.

## Naming

The Amundsen hierarchy is `Database -> Cluster -> Schema -> Table`, where `Database` holds the technology name. The cluster enters an asset's name only where the technology's Marmot name has room for it, such as the leading part of a Snowflake `database.schema.table`. Everywhere else it is an environment label and is recorded in metadata. A table keeps its own name and its MRN carries the path, for example `mrn://asset/table/postgresql/prod.public.orders`, `mrn://asset/table/mysql/shop.orders` and `mrn://asset/table/bigquery/acme.sales.orders`.

Databricks tables are filed under Unity Catalog and Power BI dashboards under `Power BI`, the providers the native plugins use. Earlier releases used `Databricks` and `PowerBI`. On the first run after upgrading, an asset under an old name moves to its new name and keeps everything added to it in Marmot. If the native plugin has already catalogued the same object, the old asset stays as it is and the run warns, so you can merge the two.

Amundsen holds no address for the systems it describes, so its MRNs have no zone. If you run two systems of one technology and their own plugins set `zone`, Amundsen's copies of those assets stay separate from them.
