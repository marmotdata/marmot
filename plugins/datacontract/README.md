The Data contract plugin imports data contracts written to the Open Data Contract Standard (ODCS) and data products written to the Open Data Product Standard (ODPS) from a local file or folder, an http or https URL, an S3 prefix or a Git repository. Each contract becomes a DataContract asset with its version, status, domain, team, service levels and quality rules, and each data product becomes a DataProduct asset with its input and output ports.

The plugin then adds what a contract says about each of its tables, views and topics (descriptions, owners, tags, columns, service levels and quality rules) to the asset that technology's own plugin catalogs, instead of creating a second one. A contract depends on each dataset it governs, a data product's input contracts feed it and it produces its output contracts.

## Supported versions

ODCS v3.0.0 to v3.2.0 and ODPS v1.0.0 and v1.1.0, in YAML or JSON. Every file is checked against the standard's published JSON schema for its `apiVersion`. ODCS v2 files and files written to the older datacontract.com specification aren't read; convert them first, for example with `datacontract export --format odcs` from the Data Contract CLI. Files in the folder that are neither a contract nor a data product are skipped.

## Before you start

Whoever runs the plugin needs read access to the files. A URL is fetched without credentials and must answer with the file itself; redirects to another host are refused. A private Git repository needs a token or SSH key, and S3 needs `s3:GetObject` and `s3:ListBucket` on the prefix. Set `link_base` to the web address of the folder, such as a repository's browse URL, to link each asset to its contract file.

## Naming

A dataset is named the way the plugin for its server's technology names it, so the contract lands on the table the PostgreSQL, Snowflake, BigQuery, Databricks (Unity Catalog), Kafka or other plugin already cataloged. For example, a `postgres` server with database `shop` and schema `sales` puts the `orders` object on `mrn://asset/table/postgresql/shop.sales.orders`.

The server's host is passed on so Marmot picks the zone of the pipeline that reads that host; when the contract's host differs from the one the pipeline connects to, map the server's name to the zone under `server_zones`.

An S3 server is linked to its bucket, which holds more than one dataset, without writing onto it. Datasets on a server type that Marmot has no plugin for, such as Vertica, are listed on the contract only.

## Limits

A file that doesn't match its schema fails the run with its file and line, unless `lenient` is set. A contract ID, a data product ID and a dataset may each be described in only one file.

A contract's description and columns show on a dataset only where the dataset's own plugin sets none, because the owning plugin's description and schema rank first; its owners, tags, service levels and quality rules are always added.

A dataset that no pipeline has cataloged yet is skipped rather than created from the contract, and the run reports it as skipped. The contract's details land on it on the first run after its own plugin catalogs it. Turn `attach_to_datasets` off to write only the contract and data product assets and their lineage.
