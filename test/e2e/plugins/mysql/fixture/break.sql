-- Applied only with E2E_BREAK_FIXTURE=1 to prove the test fails when the source drifts from expected.json. It changes a table comment, which the plugin emits as metadata, and renames a column no view reads, which the plugin emits in the schema.
ALTER TABLE shop.customers COMMENT = 'Changed by the break step';
ALTER TABLE shop.products RENAME COLUMN sku TO stock_code;
