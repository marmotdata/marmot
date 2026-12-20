-- Proves the test can fail: a column expected.json does not list.
ALTER TABLE sales.customers ADD COLUMN email text;
