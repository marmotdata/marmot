-- Applied only with E2E_BREAK_FIXTURE=1 to prove the test fails when the source drifts from expected.json.
ALTER TABLE ANALYTICS.RAW.CUSTOMERS RENAME COLUMN COUNTRY TO COUNTRY_CODE;
