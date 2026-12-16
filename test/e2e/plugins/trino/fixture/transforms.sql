CREATE SCHEMA calc.shop;
CREATE TABLE calc.shop.orders (id bigint, customer_id bigint, amount decimal(10, 2));
CREATE VIEW calc.shop.customer_totals AS SELECT customer_id, sum(amount) AS total FROM calc.shop.orders GROUP BY customer_id;
