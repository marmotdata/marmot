-- The removal step: one function goes; its asset and its CONTAINS edge must go with it.
WHENEVER SQLERROR EXIT FAILURE
DROP FUNCTION shop.order_count;
EXIT
