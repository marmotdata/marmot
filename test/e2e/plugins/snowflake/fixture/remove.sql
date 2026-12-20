-- The removal step: CUSTOMER_TOTALS goes, so its asset and the lineage into it go too; the access history rows that name it stay, as they do in Snowflake, and are skipped because the table is no longer catalogued.
DROP TABLE ANALYTICS.MART.CUSTOMER_TOTALS;
