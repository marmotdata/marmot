CREATE DATABASE shop;
CREATE TABLE shop.orders (
    id BIGINT NOT NULL COMMENT 'Order key',
    order_date DATE NOT NULL,
    customer_id BIGINT NULL,
    amount DECIMAL(10, 2) NULL DEFAULT "0"
)
DUPLICATE KEY(id, order_date)
COMMENT 'One row per order'
PARTITION BY RANGE(order_date) (
    PARTITION p2026 VALUES LESS THAN ('2027-01-01'),
    PARTITION p2027 VALUES LESS THAN ('2028-01-01')
)
DISTRIBUTED BY HASH(id) BUCKETS 2
PROPERTIES ("replication_num" = "1");
CREATE TABLE shop.customers (
    id BIGINT NOT NULL,
    name VARCHAR(100) NULL COMMENT 'Display name'
)
UNIQUE KEY(id)
DISTRIBUTED BY HASH(id) BUCKETS AUTO
PROPERTIES ("replication_num" = "1");
CREATE TABLE shop.daily_revenue (
    day DATE NOT NULL,
    revenue DECIMAL(38, 2) SUM NULL
)
AGGREGATE KEY(day)
DISTRIBUTED BY HASH(day) BUCKETS 1
PROPERTIES ("replication_num" = "1");
CREATE VIEW shop.big_orders AS SELECT id, customer_id, amount FROM shop.orders WHERE amount > 10;
CREATE VIEW shop.customer_totals AS SELECT customer_id, SUM(amount) AS total FROM shop.orders GROUP BY customer_id;
ALTER TABLE shop.orders MODIFY COMMENT 'One row per order';
