-- The shop database Dremio reads through its PostgreSQL source shop_pg.
DROP SCHEMA IF EXISTS sales CASCADE;
CREATE SCHEMA sales;
CREATE TABLE sales.customers (id integer PRIMARY KEY, name text, country text);
CREATE TABLE sales.orders (id integer PRIMARY KEY, customer_id integer, amount numeric(10, 2), placed_at timestamp);
INSERT INTO sales.customers VALUES (1, 'Ada', 'GB'), (2, 'Linus', 'FI');
INSERT INTO sales.orders VALUES (1, 1, 12.50, '2026-01-02 10:00'), (2, 1, 250.00, '2026-01-03 11:30'), (3, 2, 99.99, '2026-01-03 12:00');
