The OneTrust plugin imports the record of processing from OneTrust Data Mapping: processing activities with their purpose, legal basis and retention, the systems, applications and databases in the data inventory, vendors and legal entities. Each processing activity has a `DEPENDS_ON` edge to the inventory assets it uses and a `REFERENCES` edge to its vendors and legal entities, and each inventory asset has a `REFERENCES` edge to the vendors it shares data with. The data elements linked to processing activities and assets become glossary terms under their data categories, and each record is tagged with its categories, such as `personal-data:contact-details`. With Data Catalog access, the column classifications OneTrust Data Discovery has approved are added as tags, such as `pii:email-address`, to the tables those databases' own plugins catalog.

## Before you start

In OneTrust's **Global Settings**, create an OAuth 2.0 client credential with the `INVENTORY_READ` scope. Add `DATA_CATALOG_READ` if you turn on Data Discovery classifications. Set `hostname` to the host you sign in to OneTrust at, such as `app-eu.onetrust.com`.

OneTrust leaves a processing activity's attributes to each tenant. The plugin reads purpose, legal basis and retention from the attributes named Purpose, Legal Basis and Retention, or Retention Period, in your processing activity schema. If yours have other names, set `purpose_field`, `legal_basis_field` and `retention_field` to their field names, such as `customField1001`.

## Naming

Processing activities, inventory assets, vendors and legal entities are named by their OneTrust ID, for example `mrn://asset/processing-activity/onetrust/<id>`.

A classified column's table is named as its own plugin names it: a column in the `customers` table of schema `public` in database `shop`, scanned in a PostgreSQL data source, lands on `mrn://asset/table/postgresql/shop.public.customers`. PostgreSQL, Snowflake, MySQL, SQL Server, Oracle and Redshift data sources are supported. An inventory asset's details are added to the database its Data Catalog database is linked to, or to the asset you name for it in `asset_mappings`.

By default these tables and databases are only added to assets another pipeline already holds, because a hand-kept inventory can name systems the native pipeline filters out. Turn off `attach_only` to create them when no native pipeline runs. Map each data source name, or a whole technology such as `postgresql`, to the zone of its native pipeline in `system_zones` when those pipelines set a zone.

## Limits

The plugin never reads data subject requests, consent records or receipts, or any individual's records. Owners are recorded by the display name OneTrust gives with the record: email addresses, owners known only by an ID, vendor contacts and phone numbers are left out, and the plugin never looks people up. Data Discovery classifications still pending review, or rejected, are left out, as are hidden data elements.
