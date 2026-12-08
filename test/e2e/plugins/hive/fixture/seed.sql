CREATE DATABASE shop COMMENT 'Online shop' WITH DBPROPERTIES ('owner_team'='data');
CREATE TABLE shop.orders (id BIGINT COMMENT 'Order key', customer_id BIGINT, amount DECIMAL(10,2)) COMMENT 'One row per order' PARTITIONED BY (order_date STRING) STORED AS ORC TBLPROPERTIES ('team'='sales');
CREATE TABLE shop.customers (id BIGINT, name STRING) STORED AS TEXTFILE;
ALTER TABLE shop.orders ADD PARTITION (order_date='2026-12-01');
ALTER TABLE shop.orders ADD PARTITION (order_date='2026-12-02');
CREATE VIEW shop.customer_orders AS SELECT o.id, o.amount, c.name FROM shop.orders o JOIN shop.customers c ON o.customer_id = c.id;
