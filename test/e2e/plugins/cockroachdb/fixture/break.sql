-- Applied only with E2E_BREAK_FIXTURE=1 to prove the test fails when the source drifts from expected.json.
ALTER TABLE shop.public.orders RENAME COLUMN status TO state;
