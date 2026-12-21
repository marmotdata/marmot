The Stripe plugin catalogues how a Stripe account is set up: the account, each product with its prices, webhook endpoints and billing meters. It also describes Stripe's core objects, such as charges, customers and invoices, as tables with their documented fields. The account contains everything else. When you say where Stripe Data Pipeline delivers the account's data, each object feeds the pipeline and the pipeline produces the warehouse table that holds it.

## Customer data

The plugin never lists customers, charges, invoices, payment methods, payouts or any other record. Object schemas come from Stripe's published API description, not from the account. Prices are catalogued without their amounts and products with the keys of their metadata but not the values. Webhook endpoints are catalogued by host only, since a URL's path can carry a token, and signing secrets are never read. Of the account it keeps the public business name, country, currency and which capabilities are active, never its email, phone numbers, addresses, people or bank accounts.

## Before you start

Create a restricted key in the Stripe Dashboard under **Developers > API keys** with **Read** on Products, Prices, Webhook Endpoints and Billing Meters. A run fails when one of these reads is denied, so turn off the matching `include_` setting for anything you leave out. Use a test mode key to catalogue the account's test data and a live mode key for live data.

The tools need more: **Write** on Products for `set_product_active`, which also only changes the products listed in `tools.products`, and **Read** on Balance for `get_balance_summary`, which runs only with `tools.read_balance` on. The webhook trigger needs nothing beyond the read on Webhook Endpoints.

## Naming

Stripe's API does not say where Data Pipeline delivers, so set `data_pipeline` to the warehouse, database and schema it writes; for Snowflake that is the database created from Stripe's share. Warehouse tables are named the way the warehouse's own plugin names them: Snowflake and Redshift as `database.schema.table`, and Databricks through Unity Catalog as `catalog.schema.table`. Each table has the plural name Data Pipeline and Sigma give the object, such as `charges`. Where the warehouse plugin also catalogues a table, its description, schema and metadata win. Set `data_pipeline.zone` to the zone that plugin uses, or for Redshift give the cluster's host so Marmot can find it.

Object tables are named by account, for example `mrn://asset/table/stripe/acct_123.charge`.
