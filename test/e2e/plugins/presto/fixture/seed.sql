CREATE SCHEMA memory.shop;
CREATE TABLE memory.shop.orders (id bigint, customer_id bigint, amount decimal(10, 2), order_date date);
CREATE TABLE memory.shop.customers (id bigint, name varchar);
INSERT INTO memory.shop.orders VALUES (1, 1, 10.50, DATE '2026-12-01'), (2, 1, 20.00, DATE '2026-12-01'), (3, 2, 5.25, DATE '2026-12-02');
INSERT INTO memory.shop.customers VALUES (1, 'Ada'), (2, 'Grace');
CREATE VIEW memory.shop.big_orders AS SELECT id, customer_id, amount FROM memory.shop.orders WHERE amount > 10;
CREATE VIEW memory.shop.customer_orders AS SELECT o.id, c.name FROM memory.shop.big_orders o JOIN memory.shop.customers c ON o.customer_id = c.id;
