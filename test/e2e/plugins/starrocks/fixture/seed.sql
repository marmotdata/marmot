-- StarRocks makes no table on a disk above 95% full unless 100 GB of it is free, however little the test needs: the frontend and the backend each have the limit.
ADMIN SET FRONTEND CONFIG ("storage_usage_hard_limit_reserve_bytes" = "0");
UPDATE information_schema.be_configs SET VALUE = "0" WHERE NAME = "storage_flood_stage_left_capacity_bytes";
CREATE DATABASE shop;
CREATE TABLE shop.customers (
    id BIGINT NOT NULL COMMENT 'Customer key',
    name VARCHAR(100) NULL,
    country VARCHAR(2) NULL DEFAULT "GB"
)
PRIMARY KEY (id)
COMMENT 'People who place orders'
DISTRIBUTED BY HASH(id) BUCKETS 2
ORDER BY (name)
PROPERTIES ("replication_num" = "1");
CREATE TABLE shop.orders (
    id BIGINT NOT NULL,
    order_date DATE NOT NULL,
    customer_id BIGINT NULL,
    amount DECIMAL(10, 2) NULL
)
DUPLICATE KEY (id, order_date)
PARTITION BY RANGE (order_date) (
    PARTITION p2026 VALUES LESS THAN ("2027-01-01"),
    PARTITION p2027 VALUES LESS THAN ("2028-01-01")
)
DISTRIBUTED BY HASH(id) BUCKETS 3
PROPERTIES ("replication_num" = "1", "foreign_key_constraints" = "(customer_id) REFERENCES customers(id)");
CREATE TABLE shop.daily_revenue (
    day DATE NOT NULL,
    revenue DECIMAL(38, 2) SUM NULL
)
AGGREGATE KEY (day)
DISTRIBUTED BY HASH(day) BUCKETS 1
PROPERTIES ("replication_num" = "1");
CREATE VIEW shop.big_orders AS SELECT id, customer_id, amount FROM shop.orders WHERE amount > 10;
CREATE VIEW shop.customer_totals AS SELECT customer_id, SUM(amount) AS total FROM shop.orders GROUP BY customer_id;
