-- Applied only with E2E_BREAK_FIXTURE=1 to prove the test fails when the source drifts from expected.json.
USE shop;
GO
EXEC sp_rename 'sales.orders.status', 'state', 'COLUMN';
GO
