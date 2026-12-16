-- Fixture for the duckdb plugin test, applied to a fresh shop.duckdb. Every object here appears in expected.json; change both together.
CREATE SCHEMA inventory;

CREATE TABLE main.customers (
    id INTEGER PRIMARY KEY,
    email VARCHAR NOT NULL,
    name VARCHAR
);

CREATE TABLE main.orders (
    id INTEGER PRIMARY KEY,
    customer_id INTEGER NOT NULL REFERENCES main.customers (id),
    status VARCHAR NOT NULL DEFAULT 'new',
    quantity INTEGER DEFAULT 1
);

CREATE TABLE inventory.products (
    sku VARCHAR PRIMARY KEY,
    unit_price DECIMAL(10,2) NOT NULL
);

CREATE TABLE inventory.stock (
    sku VARCHAR NOT NULL REFERENCES inventory.products (sku),
    warehouse VARCHAR NOT NULL,
    on_hand INTEGER NOT NULL DEFAULT 0
);

CREATE VIEW main.order_emails AS
SELECT o.id AS order_id, c.email
FROM main.orders o
JOIN main.customers c ON c.id = o.customer_id;

INSERT INTO main.customers VALUES (1, 'ada@example.com', 'Ada'), (2, 'bo@example.com', NULL);
INSERT INTO main.orders (id, customer_id) VALUES (1, 1), (2, 2);
INSERT INTO inventory.products VALUES ('SKU-1', 9.99), ('SKU-2', 19.50);
INSERT INTO inventory.stock VALUES ('SKU-1', 'north', 10);
