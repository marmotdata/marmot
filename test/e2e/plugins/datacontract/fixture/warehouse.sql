-- The tables the contracts in fixture/contracts describe, cataloged by the postgresql plugin before the data contract plugin runs. Every object here appears in expected.json; change both together.
CREATE SCHEMA sales;

CREATE TABLE sales.customers (
    id integer PRIMARY KEY,
    email text NOT NULL
);

CREATE TABLE sales.orders (
    id integer PRIMARY KEY,
    customer_id integer NOT NULL,
    amount numeric(10,2) NOT NULL
);

CREATE VIEW sales.order_totals AS
    SELECT customer_id, sum(amount) AS total FROM sales.orders GROUP BY customer_id;
