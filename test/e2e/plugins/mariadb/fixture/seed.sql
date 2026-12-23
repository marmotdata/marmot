-- Fixture for the mariadb plugin test, run as root. Every object in shop appears in expected.json; change both together.
CREATE DATABASE archive;
CREATE TABLE archive.legacy_customers (id INT PRIMARY KEY);

USE shop;

CREATE TABLE customers (
    id INT PRIMARY KEY,
    email VARCHAR(255) NOT NULL,
    name VARCHAR(100),
    -- A foreign key into another database: the plugin discovers only shop, so it must not emit this edge, but the key is still listed.
    legacy_id INT NULL,
    CONSTRAINT fk_customers_legacy FOREIGN KEY (legacy_id) REFERENCES archive.legacy_customers (id)
) COMMENT = 'People who place orders';

CREATE TABLE products (
    id INT PRIMARY KEY,
    sku VARCHAR(32) NOT NULL,
    unit_price DECIMAL(10,2) NOT NULL
) COMMENT = 'Things we sell';

CREATE TABLE orders (
    id INT PRIMARY KEY,
    customer_id INT NOT NULL,
    status VARCHAR(20) NOT NULL DEFAULT 'new',
    CONSTRAINT fk_orders_customer FOREIGN KEY (customer_id) REFERENCES customers (id)
);

-- Two foreign keys to two tables give two edges.
CREATE TABLE order_items (
    order_id INT NOT NULL,
    product_id INT NOT NULL,
    quantity INT NOT NULL,
    unit_price DECIMAL(10,2) NOT NULL,
    CONSTRAINT fk_items_order FOREIGN KEY (order_id) REFERENCES orders (id),
    CONSTRAINT fk_items_product FOREIGN KEY (product_id) REFERENCES products (id)
);

-- A key to its own table over two columns: in the metadata, and no edge.
CREATE TABLE shifts (
    slot INT NOT NULL,
    site INT NOT NULL,
    previous_slot INT NULL,
    PRIMARY KEY (site, slot),
    CONSTRAINT fk_shifts_previous FOREIGN KEY (site, previous_slot) REFERENCES shifts (site, slot)
);

CREATE TABLE stock_levels (
    product_id INT NOT NULL,
    warehouse VARCHAR(20) NOT NULL,
    quantity INT NOT NULL DEFAULT 0,
    CONSTRAINT fk_stock_product FOREIGN KEY (product_id) REFERENCES products (id)
);

-- A sequence is an asset of its own with its settings as metadata.
CREATE SEQUENCE order_seq START WITH 100 INCREMENT BY 1;

CREATE VIEW order_totals AS
SELECT o.id AS order_id, o.customer_id, SUM(i.quantity * i.unit_price) AS total
FROM orders o
JOIN order_items i ON i.order_id = o.id
GROUP BY o.id, o.customer_id;

CREATE VIEW customer_emails AS
SELECT id AS customer_id, email FROM customers WHERE name IS NOT NULL;

INSERT INTO archive.legacy_customers VALUES (7);
INSERT INTO customers VALUES (1, 'ada@example.com', 'Ada', 7), (2, 'bo@example.com', NULL, NULL);
INSERT INTO products VALUES (1, 'SKU-1', 9.99), (2, 'SKU-2', 19.50), (3, 'SKU-3', 4.25);
INSERT INTO orders (id, customer_id) VALUES (1, 1), (2, 1), (3, 2);
INSERT INTO order_items VALUES (1, 1, 2, 9.99), (1, 2, 1, 19.50), (2, 3, 4, 4.25), (3, 1, 1, 9.99);
INSERT INTO shifts VALUES (1, 1, NULL);
INSERT INTO stock_levels VALUES (1, 'north', 10), (2, 'north', 5);

-- Row counts in the catalog are information_schema.TABLES.TABLE_ROWS, which ANALYZE makes exact for tables this small and refreshes in the statistics cache.
ANALYZE TABLE customers, products, orders, order_items, shifts, stock_levels;
