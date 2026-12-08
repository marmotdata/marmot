-- Applied only with E2E_BREAK_FIXTURE=1 to prove the test fails when the source drifts from expected.json. The plugin emits no columns, so this changes a table comment, which it does emit.
ALTER TABLE shop.customers COMMENT = 'Changed by the break step';
