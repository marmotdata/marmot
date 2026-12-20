-- The PostgreSQL table the order_totals_pg sink upserts into, catalogued by the postgresql plugin in the same zone so the sink's edge lands on it.
CREATE SCHEMA marts;
CREATE TABLE marts.order_totals (customer_id integer PRIMARY KEY, total numeric, orders bigint);
