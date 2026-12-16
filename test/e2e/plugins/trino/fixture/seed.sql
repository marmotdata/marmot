CREATE SCHEMA lake.shop;
CREATE TABLE lake.shop.orders (id bigint, customer_id bigint, amount decimal(10, 2), order_date date) COMMENT 'One row per order';
CREATE TABLE lake.shop.customers (id bigint, name varchar);
INSERT INTO lake.shop.orders VALUES (1, 1, 10.50, DATE '2026-12-01'), (2, 1, 20.00, DATE '2026-12-01'), (3, 2, 5.25, DATE '2026-12-02');
INSERT INTO lake.shop.customers VALUES (1, 'Ada'), (2, 'Grace');
CREATE VIEW lake.shop.big_orders AS SELECT id, customer_id, amount FROM lake.shop.orders WHERE amount > 10;
CREATE VIEW lake.shop.big_order_customers AS SELECT customer_id FROM lake.shop.big_orders;
