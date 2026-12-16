-- Applied only with E2E_BREAK_FIXTURE=1 to prove the test fails when the source drifts from expected.json.
ALTER TABLE sales.customers RENAME COLUMN email TO email_address;
