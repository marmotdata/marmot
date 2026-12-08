CREATE DATABASE shop COMMENT 'Online shop';

CREATE TABLE shop.orders
(
    id UInt64 COMMENT 'Order key',
    customer_id UInt64,
    amount Decimal(10, 2) DEFAULT 0,
    created_at DateTime
)
ENGINE = MergeTree
ORDER BY id
COMMENT 'One row per order';

CREATE TABLE shop.customers
(
    id UInt64,
    name String,
    email Nullable(String)
)
ENGINE = MergeTree
PRIMARY KEY id
ORDER BY (id, name);

CREATE TABLE shop.daily_revenue
(
    day Date,
    revenue Decimal(38, 2)
)
ENGINE = SummingMergeTree
ORDER BY day;

CREATE MATERIALIZED VIEW shop.daily_revenue_mv TO shop.daily_revenue AS
SELECT toDate(created_at) AS day, sum(amount) AS revenue
FROM shop.orders
GROUP BY day;

CREATE VIEW shop.order_totals AS
SELECT customer_id, sum(amount) AS total
FROM shop.orders
GROUP BY customer_id;

INSERT INTO shop.orders (id, customer_id, amount, created_at) VALUES
    (1, 1, 10.50, '2026-12-01 10:00:00'),
    (2, 1, 20.00, '2026-12-01 11:00:00'),
    (3, 2, 5.25, '2026-12-02 09:00:00');

INSERT INTO shop.customers VALUES (1, 'Ada', 'ada@example.com'), (2, 'Grace', NULL);
