-- The warehouse the Gravitino jdbc-postgresql catalog points at, and that the postgresql plugin catalogs first.
CREATE SCHEMA sales;

CREATE TABLE sales.customers (
    id integer PRIMARY KEY,
    name text NOT NULL,
    country text
);
COMMENT ON TABLE sales.customers IS 'People who have placed an order';
COMMENT ON COLUMN sales.customers.country IS 'ISO 3166 country code';

CREATE TABLE sales.orders (
    id integer PRIMARY KEY,
    customer_id integer NOT NULL,
    amount numeric(10,2) NOT NULL,
    placed_at timestamp
);

CREATE TABLE sales.refunds (
    id integer PRIMARY KEY,
    order_id integer NOT NULL,
    reason text
);
