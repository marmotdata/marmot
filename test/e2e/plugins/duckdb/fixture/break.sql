-- Applied only with E2E_BREAK_FIXTURE=1 to prove the test fails when the source drifts from expected.json. DuckDB refuses to alter a table another table's foreign key references, so this drops a column from a table nothing references.
ALTER TABLE main.orders DROP COLUMN quantity;
