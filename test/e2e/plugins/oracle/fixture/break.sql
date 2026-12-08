-- Applied only with E2E_BREAK_FIXTURE=1 to prove the test fails when the source drifts from expected.json.
WHENEVER SQLERROR EXIT FAILURE
ALTER TABLE shop.orders RENAME COLUMN status TO state;
EXIT
