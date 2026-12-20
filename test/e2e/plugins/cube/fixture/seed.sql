-- A small shop for the cube plugin test: customers, orders and their line items.
CREATE SCHEMA shop;

CREATE TABLE shop.customers (
    id integer PRIMARY KEY,
    name text NOT NULL,
    country text NOT NULL,
    city text NOT NULL
);

CREATE TABLE shop.orders (
    id integer PRIMARY KEY,
    customer_id integer NOT NULL REFERENCES shop.customers (id),
    status text NOT NULL,
    amount numeric(10, 2) NOT NULL,
    created_at timestamp NOT NULL
);

CREATE TABLE shop.line_items (
    id integer PRIMARY KEY,
    order_id integer NOT NULL REFERENCES shop.orders (id),
    sku text NOT NULL,
    quantity integer NOT NULL
);

INSERT INTO shop.customers VALUES
    (1, 'Ada', 'GB', 'London'),
    (2, 'Grace', 'US', 'New York'),
    (3, 'Linus', 'FI', 'Helsinki');

INSERT INTO shop.orders VALUES
    (1, 1, 'completed', 120.00, '2026-01-05 10:00:00'),
    (2, 1, 'completed', 80.50, '2026-01-06 11:30:00'),
    (3, 2, 'pending', 42.00, '2026-02-01 09:15:00'),
    (4, 3, 'cancelled', 15.25, '2026-02-03 16:45:00');

INSERT INTO shop.line_items VALUES
    (1, 1, 'MRM-001', 2),
    (2, 1, 'MRM-002', 1),
    (3, 2, 'MRM-001', 1),
    (4, 3, 'MRM-003', 4),
    (5, 4, 'MRM-002', 1);
