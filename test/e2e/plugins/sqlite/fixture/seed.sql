-- Fixture for the sqlite plugin test, applied to a fresh shop.db. Every object here appears in expected.json; change both together.
CREATE TABLE customers (
    id INTEGER PRIMARY KEY,
    email TEXT NOT NULL,
    name TEXT
);

CREATE TABLE orders (
    id INTEGER PRIMARY KEY,
    customer_id INTEGER NOT NULL REFERENCES customers (id),
    placed_at TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP,
    status VARCHAR(20) NOT NULL DEFAULT 'new'
);

CREATE TABLE products (
    sku TEXT NOT NULL PRIMARY KEY,
    unit_price NUMERIC(10,2) NOT NULL
);

-- Two foreign keys to the same table collapse into one edge; two to different tables give two.
CREATE TABLE order_items (
    order_id INTEGER NOT NULL REFERENCES orders (id),
    sku TEXT NOT NULL REFERENCES products (sku),
    quantity INTEGER NOT NULL DEFAULT 1,
    replaced_sku TEXT REFERENCES products (sku),
    PRIMARY KEY (order_id, sku)
);

CREATE VIEW order_totals AS
SELECT o.id AS order_id, o.customer_id, sum(i.quantity) AS items
FROM orders o
JOIN order_items i ON i.order_id = o.id
GROUP BY o.id, o.customer_id;

INSERT INTO customers VALUES (1, 'ada@example.com', 'Ada'), (2, 'bo@example.com', NULL);
INSERT INTO products VALUES ('SKU-1', 9.99), ('SKU-2', 19.50);
INSERT INTO orders (id, customer_id) VALUES (1, 1), (2, 2);
INSERT INTO order_items (order_id, sku, quantity) VALUES (1, 'SKU-1', 2), (1, 'SKU-2', 1), (2, 'SKU-1', 3);
