# dbt

No service. `fixture/target/` holds the three artefacts a `dbt build` of a small postgres project writes with dbt 1.9 (manifest v12, catalog v1, run-results v6), trimmed to the nodes the project has:

- source `app.orders` (raw schema), with meta and tags;
- view model `stg_orders` reading the source, with run results and catalog columns;
- table model `fct_customer_revenue` aliased to `customer_revenue`, reading `stg_orders`, with a catalog comment and a catalog-only column;
- ephemeral model `int_orders_dedup` (must produce no asset);
- snapshot `orders_snapshot` of the source, with passing unique and not_null tests on `dbt_scd_id`;
- table model `amended_orders`, which reads the ephemeral model and the snapshot, and so depends on `raw.orders` and the snapshot's table;
- seed `country_codes`;
- a not_null test on `stg_orders` (adds nothing without a unique test).

The test copies them into the stack's files directory (`MARMOT_E2E_FILES_DIR`) and sets every plugin option explicitly. `TestDBTDocumentedDefaults` runs with only the required options to check the documented defaults.

`expected_schema.json` holds the columns the plugin stores under `schema.dbt`; they are compared sorted by name because the plugin builds the list from a map.

Removal: the seed is dropped from manifest.json and its asset must be withdrawn and deleted (web/docs/docs/MRNs/index.md).

Break: `stg_orders` is switched to a table in the manifest, which changes its warehouse asset's type and MRN.

Limits: no sources.json, no S3 or git target path, and only the postgres adapter.
